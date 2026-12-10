//! 基准：严格模式相对快速模式的吞吐损耗（目标 <= 12%）与解析内存（目标 <= 96 MB）。
//!
//! 环境变量：
//!   CHAIN_NODES  节点数（默认 2_000_000）
//!   CHAIN_ROUNDS 每种模式的计时轮数（默认 15，取逐轮损耗中位数）

use cursor_chain::format::{
    node_slot_len, write_u32, HEADER_LEN, HEAD_FIELD_OFFSET, MAGIC, VERSION,
};
use cursor_chain::{walk_fast, walk_strict, TERMINATOR};
use std::time::Instant;

const PAYLOAD_LEN: usize = 16;
const MAX_DEGRADATION: f64 = 0.12;
const MAX_RSS_BYTES: u64 = 96 * 1024 * 1024;

/// 直接编码一条线性基准链（避免逐节点堆分配污染 RSS 测量）。
fn build_bench_buffer(nodes: usize) -> Vec<u8> {
    let slot = node_slot_len(PAYLOAD_LEN);
    let mut buf = vec![0u8; HEADER_LEN + nodes * slot];
    buf[0..4].copy_from_slice(&MAGIC);
    buf[4] = VERSION;
    write_u32(&mut buf, HEAD_FIELD_OFFSET, HEADER_LEN as u32);
    write_u32(&mut buf, 12, nodes as u32);
    for i in 0..nodes {
        let off = HEADER_LEN + i * slot;
        let next = if i + 1 == nodes {
            TERMINATOR
        } else {
            (off + slot) as u32
        };
        write_u32(&mut buf, off, next);
        write_u32(&mut buf, off + 4, PAYLOAD_LEN as u32);
        for (j, b) in buf[off + 8..off + 8 + PAYLOAD_LEN].iter_mut().enumerate() {
            *b = (i.wrapping_add(j) % 251) as u8;
        }
    }
    buf
}

/// 读取 /proc/self/status 的 VmHWM（峰值 RSS），单位字节。
fn peak_rss_bytes() -> u64 {
    let status = std::fs::read_to_string("/proc/self/status").expect("read status");
    for line in status.lines() {
        if let Some(rest) = line.strip_prefix("VmHWM:") {
            let kb: u64 = rest
                .trim()
                .trim_end_matches("kB")
                .trim()
                .parse()
                .expect("parse VmHWM");
            return kb * 1024;
        }
    }
    panic!("VmHWM not found");
}

/// 计时一次完整遍历，返回（耗时秒, 校验和, 节点数）。
fn time_walk(buf: &[u8], strict: bool) -> (f64, u64, usize) {
    let mut checksum = 0u64;
    let start = Instant::now();
    let mut visit = |n: cursor_chain::Node<'_>| {
        checksum = checksum
            .wrapping_add(n.offset as u64)
            .wrapping_add(n.payload.len() as u64)
            .wrapping_add(n.payload[0] as u64);
    };
    let count = if strict {
        walk_strict(buf, &mut visit)
    } else {
        walk_fast(buf, &mut visit)
    }
    .expect("bench chain must be valid");
    (start.elapsed().as_secs_f64(), checksum, count)
}

fn main() {
    let nodes: usize = std::env::var("CHAIN_NODES")
        .ok()
        .and_then(|v| v.parse().ok())
        .unwrap_or(2_000_000);
    let rounds: usize = std::env::var("CHAIN_ROUNDS")
        .ok()
        .and_then(|v| v.parse().ok())
        .unwrap_or(15);

    let buf = build_bench_buffer(nodes);
    let buf_mib = buf.len() as f64 / (1024.0 * 1024.0);
    println!("节点数 {nodes}，缓冲区 {buf_mib:.1} MiB，预热 1 轮 + {rounds} 轮配对计时");

    // 预热：触发页分配与缓存热身，不计入结果。
    let _ = time_walk(&buf, false);
    let _ = time_walk(&buf, true);

    let mut best_fast = f64::MAX;
    let mut best_strict = f64::MAX;
    let mut ratios: Vec<f64> = Vec::with_capacity(rounds);
    let mut checksum = 0u64;
    let mut count = 0usize;
    let verbose = std::env::var("CHAIN_VERBOSE").is_ok();
    for round in 0..rounds {
        // 同轮内紧邻计时两种模式，环境噪声对两者同向作用，比值稳定。
        let (tf, c, n) = time_walk(&buf, false);
        best_fast = best_fast.min(tf);
        checksum = checksum.wrapping_add(c);
        count = n;
        let (ts, c, n) = time_walk(&buf, true);
        best_strict = best_strict.min(ts);
        checksum = checksum.wrapping_add(c);
        assert_eq!(count, n, "fast/strict 节点数不一致");
        ratios.push((ts - tf) / tf);
        if verbose {
            eprintln!(
                "round {round}: fast={:.3}ms strict={:.3}ms degradation={:.2}%",
                tf * 1e3,
                ts * 1e3,
                (ts - tf) / tf * 100.0
            );
        }
    }
    assert_eq!(count, nodes);

    // 以逐轮损耗的中位数为准，消除离群轮次。
    ratios.sort_by(f64::total_cmp);
    let degradation = ratios[ratios.len() / 2];
    let fast_mnps = nodes as f64 / best_fast / 1e6;
    let strict_mnps = nodes as f64 / best_strict / 1e6;
    let rss = peak_rss_bytes();
    let rss_mib = rss as f64 / (1024.0 * 1024.0);

    println!("| 指标 | 结果 | 目标 |");
    println!("| --- | ---: | ---: |");
    println!("| 快速模式吞吐 | {fast_mnps:.2} M 节点/秒 | - |");
    println!("| 严格模式吞吐 | {strict_mnps:.2} M 节点/秒 | - |");
    println!("| 吞吐损耗 | {:.2}% | <= 12% |", degradation * 100.0);
    println!("| 峰值 RSS | {rss_mib:.1} MiB | <= 96 MiB |");
    println!("| 遍历节点数 | {count} | {nodes} |");
    println!("(checksum {checksum:#x})");

    assert!(
        degradation <= MAX_DEGRADATION,
        "吞吐损耗 {:.2}% 超过 12%",
        degradation * 100.0
    );
    assert!(
        rss <= MAX_RSS_BYTES,
        "峰值 RSS {rss_mib:.1} MiB 超过 96 MiB"
    );
    println!("基准达标。");
}
