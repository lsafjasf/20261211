use nested_codec::{decode, decode_unchecked, encode, Budgets, Value};
use std::sync::Arc;
use std::time::Instant;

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

fn run(input: &Arc<Vec<u8>>, threads: usize, iters: usize, checked: bool) -> f64 {
    let start = Instant::now();
    let handles: Vec<_> = (0..threads)
        .map(|_| {
            let input = Arc::clone(input);
            std::thread::spawn(move || {
                let budgets = Budgets::default();
                for _ in 0..iters {
                    let v = if checked {
                        decode(&input, budgets).unwrap()
                    } else {
                        decode_unchecked(&input).unwrap()
                    };
                    std::hint::black_box(v);
                }
            })
        })
        .collect();
    for h in handles {
        h.join().unwrap();
    }
    (input.len() * iters * threads) as f64 / start.elapsed().as_secs_f64() / 1e6
}

fn main() {
    let threads = std::thread::available_parallelism()
        .map(|n| n.get())
        .unwrap_or(4);
    let input = Arc::new(sample());
    println!("sample: {} bytes, threads: {threads}", input.len());
    run(&input, threads, 20, true);
    run(&input, threads, 20, false);
    let mut best_checked = 0.0f64;
    let mut best_unchecked = 0.0f64;
    for _ in 0..5 {
        best_checked = best_checked.max(run(&input, threads, 300, true));
        best_unchecked = best_unchecked.max(run(&input, threads, 300, false));
    }
    println!("unchecked: {best_unchecked:.1} MB/s (aggregate)");
    println!("budgeted : {best_checked:.1} MB/s (aggregate)");
    println!(
        "overhead : {:.2}%",
        (1.0 - best_checked / best_unchecked) * 100.0
    );
}
