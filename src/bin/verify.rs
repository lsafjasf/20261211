use std::hint::black_box;
use std::sync::Arc;
use std::time::{Duration, Instant};
use version_store::{Config, Store};

const MAX_P99_MS: f64 = 200.0;
const MAX_RSS_MIB: f64 = 512.0;
const MIN_REDUCTION_PERCENT: f64 = 25.0;

fn env_usize(name: &str, default: usize) -> usize {
    std::env::var(name)
        .ok()
        .and_then(|value| value.parse().ok())
        .unwrap_or(default)
}

fn rss_mib() -> f64 {
    let status = std::fs::read_to_string("/proc/self/status").unwrap_or_default();
    for line in status.lines() {
        if let Some(rest) = line.strip_prefix("VmRSS:") {
            let kib: f64 = rest
                .split_whitespace()
                .next()
                .and_then(|value| value.parse().ok())
                .unwrap_or(0.0);
            return kib / 1024.0;
        }
    }
    0.0
}

fn p99(samples: &mut [Duration]) -> f64 {
    samples.sort_unstable();
    if samples.is_empty() {
        return 0.0;
    }
    let rank = samples.len() * 99 / 100;
    samples[rank.min(samples.len() - 1)].as_secs_f64() * 1_000.0
}

fn main() {
    let keys = env_usize("VERIFY_KEYS", 250_000);
    let rounds = env_usize("VERIFY_ROUNDS", 30);
    let store = Store::new(Config {
        flush_entries: keys * 2,
        compaction_trigger_segments: 4,
        snapshot_ttl: Duration::from_secs(600),
        background_compaction: false,
    });

    let build_start = Instant::now();
    for layer in 0..2usize {
        write_layer(&store, keys, layer);
        store.flush();
    }
    store.compact_now();
    for layer in 2..4usize {
        write_layer(&store, keys, layer);
        store.flush();
    }
    let build_ms = build_start.elapsed().as_secs_f64() * 1_000.0;

    let mut samples = Vec::with_capacity(rounds);
    let mut checked_rows = 0usize;
    for round in 0..rounds {
        let snapshot = store.snapshot();
        assert_eq!(snapshot.seq(), store.stats().sequence);
        let started = Instant::now();
        let mut previous: Option<Arc<[u8]>> = None;
        let mut rows = 0usize;
        for (key, value) in snapshot.iter() {
            if let Some(previous) = &previous {
                assert!(
                    previous < &key,
                    "duplicate or out-of-order key in round {round}"
                );
            }
            let position: usize = std::str::from_utf8(&key[2..])
                .expect("numeric key")
                .parse()
                .expect("numeric key");
            assert_eq!(position, rows, "missing key in round {round}");
            assert_eq!(&value[..], b"value-layer-3", "stale value in round {round}");
            previous = Some(key);
            rows += 1;
        }
        assert_eq!(rows, keys, "row count mismatch in round {round}");
        checked_rows += rows;
        samples.push(started.elapsed());
    }

    let before = store.stats();
    let compaction = store.compact_now();
    let after = store.stats();
    let rss = rss_mib();
    let p99_ms = p99(&mut samples);

    println!("dataset_keys={keys} rounds={rounds} build_ms={build_ms:.1}");
    println!("iter_p99_ms={p99_ms:.2} limit_ms={MAX_P99_MS:.0} checked_rows={checked_rows}");
    println!(
        "rss_mib={rss:.1} limit_mib={MAX_RSS_MIB:.0} retained_before_bytes={} retained_after_bytes={}",
        before.retained_bytes, after.retained_bytes
    );
    println!(
        "compaction_reduction_percent={:.2} reclaimed_bytes={} limit_percent={:.0}",
        compaction.reduction_percent(),
        compaction.reclaimed_bytes,
        MIN_REDUCTION_PERCENT
    );

    drop(store);
    let background_keys = keys.min(80_000);
    let (background_reduction, background_reclaimed, background_retained) =
        background_reduction(background_keys);
    println!(
        "background_reduction_percent={background_reduction:.2} reclaimed_bytes={background_reclaimed} retained_bytes={background_retained}"
    );

    let correctness_ok = checked_rows == keys * rounds;
    let p99_ok = p99_ms <= MAX_P99_MS;
    let rss_ok = rss > 0.0 && rss <= MAX_RSS_MIB;
    let reduction_ok = compaction.reduction_percent() >= MIN_REDUCTION_PERCENT;
    let background_ok = background_reduction >= MIN_REDUCTION_PERCENT;
    black_box(&samples);
    if !(correctness_ok && p99_ok && rss_ok && reduction_ok && background_ok) {
        eprintln!("VERIFY FAILED");
        std::process::exit(1);
    }
    println!("VERIFY PASS");
}

fn write_layer(store: &Store, keys: usize, layer: usize) {
    let value = format!("value-layer-{layer}");
    for key in 0..keys {
        store.put(format!("k-{key:06}"), &value);
    }
}

fn background_reduction(keys: usize) -> (f64, u64, u64) {
    let store = Store::new(Config {
        flush_entries: keys * 2,
        compaction_trigger_segments: 4,
        snapshot_ttl: Duration::from_secs(600),
        background_compaction: true,
    });
    for layer in 0..4usize {
        write_layer(&store, keys, layer);
        store.flush();
    }

    let deadline = Instant::now() + Duration::from_secs(8);
    loop {
        let stats = store.stats();
        if stats.compactions > 0 && stats.segments <= 1 {
            let total = stats.reclaimed_bytes + stats.retained_bytes as u64;
            let percent = 100.0 * stats.reclaimed_bytes as f64 / total.max(1) as f64;
            store.shutdown();
            return (percent, stats.reclaimed_bytes, stats.retained_bytes as u64);
        }
        assert!(Instant::now() < deadline, "background compaction timed out");
        std::thread::sleep(Duration::from_millis(10));
    }
}
