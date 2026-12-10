use nested_codec::{decode, Budgets, Value};

fn vm_rss_bytes() -> u64 {
    let status = std::fs::read_to_string("/proc/self/status").unwrap();
    let line = status.lines().find(|l| l.starts_with("VmRSS:")).unwrap();
    let kb: u64 = line.split_whitespace().nth(1).unwrap().parse().unwrap();
    kb * 1024
}

const MEMORY_LIMIT: u64 = 192 * 1024 * 1024;

/// Decode a large but legal message and verify total process RSS stays
/// under 192 MB while the decoded tree is alive.
#[test]
fn large_legal_message_stays_under_memory_limit() {
    const ELEMENTS: usize = 800_000;
    const PAYLOAD: usize = 32;

    let items: Vec<Value> = (0..ELEMENTS)
        .map(|i| {
            if i % 4 == 0 {
                Value::Int(i as u64)
            } else {
                Value::Bytes(vec![0x5A; PAYLOAD])
            }
        })
        .collect();
    let root = Value::Message(items);
    let input = nested_codec::encode(&root);

    let budgets = Budgets::new(8, 128 * 1024 * 1024, ELEMENTS as u64);
    let decoded = decode(&input, budgets).unwrap();
    assert_eq!(decoded.element_count(), ELEMENTS as u64 + 1);

    // Touch every leaf so lazy paging cannot hide the real footprint.
    let mut sink: u64 = 0;
    if let Value::Message(items) = &decoded {
        for item in items {
            match item {
                Value::Int(n) => sink ^= n,
                Value::Bytes(b) => sink ^= b[0] as u64,
                Value::Message(_) => unreachable!(),
            }
        }
    }
    std::hint::black_box(sink);

    let rss = vm_rss_bytes();
    eprintln!("VmRSS with decoded tree alive: {:.1} MiB", rss as f64 / 1048576.0);
    assert!(
        rss < MEMORY_LIMIT,
        "VmRSS {rss} bytes exceeds {MEMORY_LIMIT} bytes"
    );
    drop(decoded);
}
