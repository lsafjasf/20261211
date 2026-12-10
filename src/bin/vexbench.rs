use std::hint::black_box;
use std::io::{self, Read};
use std::process::ExitCode;
use std::time::{Duration, Instant};

use vex_frame::{
    encode_record_v1, ExtensionInput, ExtensionRegistry, RecordReader, HEADER_LEN, MAGIC,
};

const DEFAULT_RECORDS: usize = 250_000;
const RUNS: usize = 3;
const MIN_THROUGHPUT_RATIO: f64 = 0.90;
const MAX_RSS_KIB: usize = 128 * 1024;

fn main() -> ExitCode {
    let args = std::env::args().skip(1).collect::<Vec<_>>();
    let check = args.iter().any(|arg| arg == "--check");
    let records = parse_records(&args).unwrap_or(DEFAULT_RECORDS);
    if records == 0 {
        eprintln!("--records must be greater than zero");
        return ExitCode::FAILURE;
    }

    let frame = benchmark_frame();
    let logical_bytes = frame.len().saturating_mul(records);
    let registry = benchmark_registry();

    let (baseline_time, baseline_records) =
        median_run(|| scan_legacy(RepeatReader::new(&frame, records)).unwrap());
    let (decode_time, decoded_records) =
        median_run(|| scan_versioned(RepeatReader::new(&frame, records), &registry).unwrap());

    let baseline_mib_s = mib_per_second(logical_bytes, baseline_time);
    let decode_mib_s = mib_per_second(logical_bytes, decode_time);
    let ratio = decode_mib_s / baseline_mib_s;
    let peak_rss = peak_rss_kib();

    println!("records:            {records}");
    println!("logical bytes:      {logical_bytes}");
    println!("baseline:           {baseline_mib_s:.1} MiB/s");
    println!("versioned decoder:  {decode_mib_s:.1} MiB/s");
    println!("throughput ratio:   {:.1}%", ratio * 100.0);
    println!("peak RSS:           {} KiB", peak_rss);
    println!("records scanned:    {baseline_records} / {decoded_records}");

    let throughput_ok = ratio >= MIN_THROUGHPUT_RATIO;
    let memory_ok = peak_rss == 0 || peak_rss <= MAX_RSS_KIB;
    if check && (!throughput_ok || !memory_ok) {
        eprintln!(
            "check failed: throughput >= {:.0}% and RSS <= {} MiB required",
            MIN_THROUGHPUT_RATIO * 100.0,
            MAX_RSS_KIB / 1024
        );
        return ExitCode::FAILURE;
    }
    if throughput_ok && memory_ok {
        println!("check:              PASS");
    } else {
        println!("check:              FAIL");
    }
    ExitCode::SUCCESS
}

fn parse_records(args: &[String]) -> Option<usize> {
    let position = args.iter().position(|arg| arg == "--records")?;
    args.get(position + 1)?.parse().ok()
}

fn median_run<F>(mut operation: F) -> (Duration, u64)
where
    F: FnMut() -> u64,
{
    black_box(operation());
    let mut samples = Vec::with_capacity(RUNS);
    let mut result = 0;
    for _ in 0..RUNS {
        let started = Instant::now();
        result = black_box(operation());
        samples.push(started.elapsed());
    }
    samples.sort_unstable();
    (samples[samples.len() / 2], result)
}

fn mib_per_second(bytes: usize, elapsed: Duration) -> f64 {
    bytes as f64 / elapsed.as_secs_f64() / (1024.0 * 1024.0)
}

fn benchmark_registry() -> ExtensionRegistry {
    let mut registry = ExtensionRegistry::new();
    for id in [1, 2, 3] {
        for version in 1..=3 {
            registry.register(id, version).unwrap();
        }
    }
    registry
}

fn benchmark_frame() -> Vec<u8> {
    let core = (0..64).map(|offset| offset as u8).collect::<Vec<_>>();
    let payload_a = vec![0x11; 32];
    let payload_b = vec![0x22; 17];
    let payload_d = vec![0x44; 64];
    encode_record_v1(
        &core,
        &[
            ExtensionInput::new(1, 2, &payload_a),
            ExtensionInput::new(2, 1, &payload_b),
            ExtensionInput::new(99, 9, &[]),
            ExtensionInput::new(3, 3, &payload_d),
        ],
    )
    .unwrap()
}

fn scan_versioned<R: Read>(reader: R, registry: &ExtensionRegistry) -> io::Result<u64> {
    let mut reader = RecordReader::new(reader);
    let mut records = 0_u64;
    let mut known = 0_usize;
    let mut unknown = 0_usize;
    let mut checksum = 0_u64;
    while let Some(record) = reader.next_record(registry).map_err(stream_to_io)? {
        records += 1;
        for extension in &record.extensions {
            checksum ^= extension.key.id as u64
                + extension.key.version as u64
                + extension.flags as u64
                + extension.payload.len() as u64;
            if extension.is_known() {
                known += 1;
            } else {
                unknown += 1;
            }
        }
    }
    black_box((checksum, known, unknown));
    Ok(records)
}

fn scan_legacy<R: Read>(mut reader: R) -> io::Result<u64> {
    let mut header = [0_u8; HEADER_LEN];
    let mut body = Vec::<u8>::new();
    let mut records = 0_u64;

    loop {
        let read = read_full(&mut reader, &mut header)?;
        if read == 0 {
            break;
        }
        if read != HEADER_LEN {
            return Err(io::ErrorKind::UnexpectedEof.into());
        }
        if header[..MAGIC.len()] != MAGIC {
            return Err(io::ErrorKind::InvalidData.into());
        }
        let body_len = u32::from_le_bytes([header[8], header[9], header[10], header[11]]) as usize;
        body.resize(body_len, 0);
        if read_full(&mut reader, &mut body)? != body_len {
            return Err(io::ErrorKind::UnexpectedEof.into());
        }
        scan_legacy_body(&body)?;
        records += 1;
    }
    Ok(records)
}

fn scan_legacy_body(body: &[u8]) -> io::Result<()> {
    if body.len() < 4 {
        return Err(io::ErrorKind::InvalidData.into());
    }
    let core_len = u32::from_le_bytes([body[0], body[1], body[2], body[3]]) as usize;
    let mut cursor = 4_usize
        .checked_add(core_len)
        .filter(|end| *end <= body.len())
        .ok_or(io::ErrorKind::InvalidData)?;
    if body.len() - cursor < 4 {
        return Err(io::ErrorKind::InvalidData.into());
    }
    let extension_count = u32::from_le_bytes([
        body[cursor],
        body[cursor + 1],
        body[cursor + 2],
        body[cursor + 3],
    ]) as usize;
    cursor += 4;
    if extension_count > (body.len() - cursor) / 10 {
        return Err(io::ErrorKind::InvalidData.into());
    }

    #[derive(Clone, Copy)]
    struct LegacyExtension<'a> {
        id: u16,
        version: u16,
        flags: u16,
        payload: &'a [u8],
    }

    let mut extensions = Vec::with_capacity(extension_count);
    for _ in 0..extension_count {
        if body.len() - cursor < 10 {
            return Err(io::ErrorKind::InvalidData.into());
        }
        let id = u16::from_le_bytes([body[cursor], body[cursor + 1]]);
        let version = u16::from_le_bytes([body[cursor + 2], body[cursor + 3]]);
        let flags = u16::from_le_bytes([body[cursor + 4], body[cursor + 5]]);
        let payload_len = u32::from_le_bytes([
            body[cursor + 6],
            body[cursor + 7],
            body[cursor + 8],
            body[cursor + 9],
        ]) as usize;
        cursor += 10;
        let end = cursor
            .checked_add(payload_len)
            .filter(|end| *end <= body.len())
            .ok_or(io::ErrorKind::InvalidData)?;
        extensions.push(LegacyExtension {
            id,
            version,
            flags,
            payload: &body[cursor..end],
        });
        cursor = end;
    }
    if cursor != body.len() {
        return Err(io::ErrorKind::InvalidData.into());
    }
    let mut checksum = 0_u64;
    for extension in &extensions {
        checksum ^= extension.id as u64
            + extension.version as u64
            + extension.flags as u64
            + extension.payload.len() as u64;
    }
    black_box(checksum);
    Ok(())
}

fn read_full<R: Read>(reader: &mut R, output: &mut [u8]) -> io::Result<usize> {
    let mut offset = 0;
    while offset < output.len() {
        match reader.read(&mut output[offset..]) {
            Ok(0) => break,
            Ok(read) => offset += read,
            Err(error) if error.kind() == io::ErrorKind::Interrupted => continue,
            Err(error) => return Err(error),
        }
    }
    Ok(offset)
}

fn stream_to_io(error: vex_frame::StreamError) -> io::Error {
    match error {
        vex_frame::StreamError::Io(error) => error,
        other => io::Error::new(io::ErrorKind::InvalidData, other),
    }
}

struct RepeatReader<'a> {
    frame: &'a [u8],
    remaining: usize,
    offset: usize,
}

impl<'a> RepeatReader<'a> {
    fn new(frame: &'a [u8], remaining: usize) -> Self {
        assert!(!frame.is_empty());
        Self {
            frame,
            remaining,
            offset: 0,
        }
    }
}

impl Read for RepeatReader<'_> {
    fn read(&mut self, output: &mut [u8]) -> io::Result<usize> {
        let mut written = 0;
        while written < output.len() && self.remaining > 0 {
            let available = self.frame.len() - self.offset;
            let amount = available.min(output.len() - written);
            output[written..written + amount]
                .copy_from_slice(&self.frame[self.offset..self.offset + amount]);
            written += amount;
            self.offset += amount;
            if self.offset == self.frame.len() {
                self.offset = 0;
                self.remaining -= 1;
            }
        }
        Ok(written)
    }
}

#[cfg(target_os = "linux")]
fn peak_rss_kib() -> usize {
    std::fs::read_to_string("/proc/self/status")
        .ok()
        .and_then(|status| {
            status.lines().find_map(|line| {
                let value = line.strip_prefix("VmHWM:")?;
                value.split_whitespace().next()?.parse().ok()
            })
        })
        .unwrap_or(0)
}

#[cfg(not(target_os = "linux"))]
fn peak_rss_kib() -> usize {
    0
}
