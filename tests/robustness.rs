use nested_codec::{decode, Budgets, DecodeError};
use std::time::{Duration, Instant};

const TIME_LIMIT: Duration = Duration::from_secs(1);

/// Build a raw nesting bomb: `levels` nested empty messages, encoded
/// directly (bypassing `encode`, whose recursion we do not stress here).
fn nesting_bomb(levels: usize) -> Vec<u8> {
    // Innermost: 0x02 0x00. Level k wraps level k-1 as 0x02 varint(len) + body.
    // Compute sizes bottom-up, then write the buffer outside-in: O(n) total.
    let mut sizes = Vec::with_capacity(levels + 1);
    sizes.push(0usize); // empty body
    for k in 1..=levels {
        let inner = sizes[k - 1];
        sizes.push(1 + varint_width(inner as u64) + inner);
    }
    let mut out = vec![0u8; sizes[levels]];
    let mut pos = 0usize;
    for k in (1..=levels).rev() {
        out[pos] = 0x02;
        pos += 1;
        let mut len = sizes[k - 1] as u64;
        loop {
            let byte = (len & 0x7f) as u8;
            len >>= 7;
            if len == 0 {
                out[pos] = byte;
                pos += 1;
                break;
            }
            out[pos] = byte | 0x80;
            pos += 1;
        }
    }
    out
}

fn varint_width(mut value: u64) -> usize {
    let mut width = 1;
    while value >= 0x80 {
        value >>= 7;
        width += 1;
    }
    width
}

fn assert_fast_reject(input: &[u8], budgets: Budgets, want: DecodeError) {
    let start = Instant::now();
    let result = decode(input, budgets);
    let elapsed = start.elapsed();
    assert_eq!(result, Err(want));
    assert!(
        elapsed < TIME_LIMIT,
        "rejection took {elapsed:?}, limit is {TIME_LIMIT:?}"
    );
}

#[test]
fn deep_nesting_bomb_rejected_fast() {
    let bomb = nesting_bomb(1_000_000);
    assert_fast_reject(&bomb, Budgets::new(100, u64::MAX, u64::MAX), DecodeError::DepthLimit);
}

#[test]
fn element_bomb_rejected_fast() {
    // 5M tiny ints on the wire, element budget of 1_000.
    let mut input = Vec::with_capacity(10_000_000);
    for _ in 0..5_000_000 {
        input.push(0x00);
        input.push(0x01);
    }
    assert_fast_reject(&input, Budgets::new(u32::MAX, u64::MAX, 1_000), DecodeError::ElementLimit);
}

#[test]
fn byte_bomb_rejected_before_scanning() {
    let input = vec![0x00u8; 64 * 1024 * 1024];
    let budgets = Budgets::new(u32::MAX, 1024 * 1024, u64::MAX);
    assert_fast_reject(&input, budgets, DecodeError::ByteLimit);
}

#[test]
fn huge_declared_length_rejected_fast() {
    // Declares a 4 GiB byte string inside a 2-byte buffer.
    let input = [0x01, 0x80, 0x80, 0x80, 0x80, 0x08, 0xAA, 0xBB];
    assert_fast_reject(&input, Budgets::default(), DecodeError::Truncated);
}

#[test]
fn malformed_varint_rejected_fast() {
    let input = [0x00, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF];
    assert_fast_reject(&input, Budgets::default(), DecodeError::Malformed);
}

#[test]
fn mixed_bomb_rejected_fast() {
    // Deep nesting that also explodes in element count near the leaves.
    let mut input = nesting_bomb(50_000);
    for _ in 0..1_000_000 {
        input.push(0x00);
        input.push(0x00);
    }
    let budgets = Budgets::new(1_000, 64 * 1024 * 1024, 10_000);
    let start = Instant::now();
    assert!(decode(&input, budgets).is_err());
    assert!(start.elapsed() < TIME_LIMIT);
}
