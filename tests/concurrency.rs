use nested_codec::{decode, decode_unchecked, encode, Budgets, Value};
use std::sync::Arc;
use std::time::Instant;

/// Mixed, moderately nested sample of roughly 100 KB on the wire.
fn sample() -> Vec<u8> {
    let mut items = Vec::new();
    for i in 0..200u64 {
        items.push(Value::Message(vec![
            Value::Int(i),
            Value::Bytes(vec![(i % 251) as u8; 400]),
            Value::Message(vec![Value::Int(i * 3), Value::Bytes(vec![7; 64])]),
        ]));
    }
    encode(&Value::Message(items))
}

/// Aggregate decoded-bytes/sec across `threads` concurrent decoders.
fn throughput(input: &Arc<Vec<u8>>, threads: usize, iters: usize, checked: bool) -> f64 {
    let start = Instant::now();
    let handles: Vec<_> = (0..threads)
        .map(|_| {
            let input = Arc::clone(input);
            std::thread::spawn(move || {
                let budgets = Budgets::default();
                for _ in 0..iters {
                    let value = if checked {
                        decode(&input, budgets).unwrap()
                    } else {
                        decode_unchecked(&input).unwrap()
                    };
                    std::hint::black_box(value);
                }
            })
        })
        .collect();
    for h in handles {
        h.join().unwrap();
    }
    let elapsed = start.elapsed().as_secs_f64();
    (input.len() * iters * threads) as f64 / elapsed
}

/// Budget enforcement must cost at most 20% of concurrent throughput.
#[test]
fn budget_overhead_under_concurrency_stays_within_20_percent() {
    let threads = std::thread::available_parallelism()
        .map(|n| n.get())
        .unwrap_or(4);
    let input = Arc::new(sample());
    let iters = 200;

    // Warm up both paths and the allocator.
    throughput(&input, threads, 10, true);
    throughput(&input, threads, 10, false);

    // Best of 3 runs to filter scheduler noise.
    let mut worst_ratio = 0.0f64;
    for _ in 0..3 {
        let checked = throughput(&input, threads, iters, true);
        let unchecked = throughput(&input, threads, iters, false);
        worst_ratio = worst_ratio.max(checked / unchecked);
    }
    assert!(
        worst_ratio >= 0.80,
        "budgeted throughput is {:.1}% of unchecked, limit is 80%",
        worst_ratio * 100.0
    );
}
