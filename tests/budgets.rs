use nested_codec::{decode, encode, Budgets, DecodeError, Value};

fn ints(n: usize) -> Value {
    Value::Message((0..n as u64).map(Value::Int).collect())
}

/// Chain of `levels` nested messages, innermost empty. Tree depth = levels.
fn nest(levels: u32) -> Value {
    let mut v = Value::Message(vec![]);
    for _ in 1..levels {
        v = Value::Message(vec![v]);
    }
    v
}

#[test]
fn roundtrip() {
    let sample = Value::Message(vec![
        Value::Int(300),
        Value::Bytes(b"hello".to_vec()),
        Value::Message(vec![Value::Int(1), Value::Message(vec![])]),
    ]);
    let bytes = encode(&sample);
    let back = decode(&bytes, Budgets::default()).unwrap();
    assert_eq!(back, sample);
}

#[test]
fn depth_boundary_exact_limit_succeeds() {
    for levels in [1u32, 2, 7, 64, 128] {
        let bytes = encode(&nest(levels));
        let budgets = Budgets::new(levels, u64::MAX, u64::MAX);
        assert!(decode(&bytes, budgets).is_ok(), "levels={levels}");
    }
}

#[test]
fn depth_one_over_limit_always_fails() {
    for levels in [2u32, 3, 8, 65, 129, 1000] {
        let bytes = encode(&nest(levels));
        let budgets = Budgets::new(levels - 1, u64::MAX, u64::MAX);
        assert_eq!(
            decode(&bytes, budgets),
            Err(DecodeError::DepthLimit),
            "levels={levels}"
        );
    }
}

#[test]
fn element_boundary_exact_limit_succeeds() {
    for count in [0usize, 1, 10, 10_000] {
        let bytes = encode(&ints(count));
        let budgets = Budgets::new(u32::MAX, u64::MAX, count as u64);
        assert!(decode(&bytes, budgets).is_ok(), "count={count}");
    }
}

#[test]
fn elements_one_over_limit_always_fails() {
    for count in [0usize, 1, 10, 10_000] {
        let bytes = encode(&ints(count + 1));
        let budgets = Budgets::new(u32::MAX, u64::MAX, count as u64);
        assert_eq!(
            decode(&bytes, budgets),
            Err(DecodeError::ElementLimit),
            "count={count}"
        );
    }
}

#[test]
fn nested_messages_count_as_elements() {
    // 3 nested-message items + 2 ints = 5 elements.
    let sample = Value::Message(vec![
        Value::Message(vec![Value::Int(1)]),
        Value::Message(vec![]),
        Value::Int(2),
    ]);
    let bytes = encode(&sample);
    assert!(decode(&bytes, Budgets::new(u32::MAX, u64::MAX, 4)).is_ok());
    assert_eq!(
        decode(&bytes, Budgets::new(u32::MAX, u64::MAX, 3)),
        Err(DecodeError::ElementLimit)
    );
}

#[test]
fn byte_boundary_exact_limit_succeeds() {
    let sample = Value::Message(vec![
        Value::Bytes(vec![0xAB; 1000]),
        nest(10),
        Value::Int(u64::MAX),
    ]);
    let bytes = encode(&sample);
    let budgets = Budgets::new(u32::MAX, bytes.len() as u64, u64::MAX);
    assert!(decode(&bytes, budgets).is_ok());
}

#[test]
fn bytes_one_over_limit_always_fails() {
    let sample = Value::Message(vec![Value::Bytes(vec![0xAB; 1000]), nest(10)]);
    let bytes = encode(&sample);
    let budgets = Budgets::new(u32::MAX, bytes.len() as u64 - 1, u64::MAX);
    assert_eq!(decode(&bytes, budgets), Err(DecodeError::ByteLimit));
}

#[test]
fn budgets_are_independent() {
    // A deep-but-small message passes with tight byte/element budgets
    // and fails only on depth; a wide flat message fails only on elements.
    let deep = encode(&nest(50));
    let r = decode(&deep, Budgets::new(10, u64::MAX, u64::MAX));
    assert_eq!(r, Err(DecodeError::DepthLimit));

    let wide = encode(&ints(50));
    let r = decode(&wide, Budgets::new(1, u64::MAX, u64::MAX));
    assert!(r.is_ok(), "depth budget must not count flat items");
    let r = decode(&wide, Budgets::new(u32::MAX, u64::MAX, 49));
    assert_eq!(r, Err(DecodeError::ElementLimit));
}

#[test]
fn structural_errors() {
    // Unknown tag.
    assert_eq!(
        decode(&[0x7F], Budgets::default()),
        Err(DecodeError::Malformed)
    );
    // Declared length overruns the buffer.
    assert_eq!(
        decode(&[0x01, 0x10, 0x00], Budgets::default()),
        Err(DecodeError::Truncated)
    );
    // Nested message overruns its parent region.
    assert_eq!(
        decode(&[0x02, 0x02, 0x02, 0x05], Budgets::default()),
        Err(DecodeError::Truncated)
    );
    // Unterminated varint.
    assert_eq!(
        decode(&[0x00, 0x80], Budgets::default()),
        Err(DecodeError::Truncated)
    );
    // Varint longer than 64 bits.
    assert_eq!(
        decode(&[0x00, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0x7F],
            Budgets::default()),
        Err(DecodeError::Malformed)
    );
}
