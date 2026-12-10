//! 验收测试：健康链读取、三类非法链识别与错误位置精确性。

use cursor_chain::{encode_linear, parse_fast, parse_strict, ChainBuilder, ChainError, TERMINATOR};

/// 健康线性链：严格模式必须 100% 读出，且与快速模式逐字节一致。
#[test]
fn healthy_chain_reads_fully() {
    let payloads: Vec<Vec<u8>> = (0..500).map(|i| vec![(i % 251) as u8; i % 37]).collect();
    let mut b = ChainBuilder::new();
    for p in &payloads {
        b.add(p);
    }
    let buf = b.encode_linear();

    let strict = parse_strict(&buf).expect("healthy chain must parse");
    let fast = parse_fast(&buf).expect("healthy chain must parse");
    assert_eq!(strict, fast);
    assert_eq!(strict.len(), payloads.len());
    for (node, want) in strict.iter().zip(payloads.iter()) {
        assert_eq!(node.payload, want.as_slice());
    }
    for (i, node) in strict.iter().enumerate() {
        let want = if i + 1 == strict.len() {
            TERMINATOR
        } else {
            strict[i + 1].offset as u32
        };
        assert_eq!(node.next, want);
    }
}

/// 空链（head = TERMINATOR）合法，节点数为 0。
#[test]
fn empty_chain_is_valid() {
    let buf = encode_linear(&[]);
    assert_eq!(parse_strict(&buf).unwrap().len(), 0);
    assert_eq!(parse_fast(&buf).unwrap().len(), 0);
}

/// 单节点、零长度载荷。
#[test]
fn single_node_empty_payload() {
    let buf = encode_linear(&[b""]);
    let nodes = parse_strict(&buf).unwrap();
    assert_eq!(nodes.len(), 1);
    assert_eq!(nodes[0].payload, b"");
    assert_eq!(nodes[0].next, TERMINATOR);
}

/// 回环：C 的 next 指回 B，错误位置必须是 C 的偏移。
#[test]
fn loop_detected_at_exact_node() {
    let mut b = ChainBuilder::new();
    b.add(b"aaa");
    b.add(b"bb");
    b.add(b"cccc");
    let off_b = b.offset_of(1);
    let off_c = b.offset_of(2);
    b.set_link(2, off_b); // C -> B，构成 B -> C -> B 回环
    let buf = b.encode(b.offset_of(0));

    let err = parse_strict(&buf).unwrap_err();
    assert_eq!(
        err,
        ChainError::Loop {
            at: off_c as usize,
            target: off_b,
        }
    );
    assert_eq!(err.position(), off_c as usize);
}

/// 自环：A 的 next 指向自身。
#[test]
fn self_loop_detected() {
    let mut b = ChainBuilder::new();
    b.add(b"x");
    let off_a = b.offset_of(0);
    b.set_link(0, off_a);
    let buf = b.encode(off_a);

    let err = parse_strict(&buf).unwrap_err();
    assert_eq!(
        err,
        ChainError::Loop {
            at: off_a as usize,
            target: off_a,
        }
    );
}

/// head 直接进入回环子链（跳过部分节点合法，回环仍须报出）。
#[test]
fn loop_via_head_entry() {
    let mut b = ChainBuilder::new();
    b.add(b"n0");
    b.add(b"n1");
    b.add(b"n2");
    let off_1 = b.offset_of(1);
    let off_2 = b.offset_of(2);
    b.set_link(2, off_1); // n2 -> n1
    let buf = b.encode(off_1); // head 指向 n1

    let err = parse_strict(&buf).unwrap_err();
    assert_eq!(
        err,
        ChainError::Loop {
            at: off_2 as usize,
            target: off_1,
        }
    );
}

/// 越界跳转：next 指向缓冲区末尾之外，错误位置为含该链接的节点。
#[test]
fn out_of_bounds_detected_at_exact_node() {
    let mut b = ChainBuilder::new();
    b.add(b"first");
    b.add(b"second");
    let off_second = b.offset_of(1);
    let buf_len = b.encode_linear().len() as u32;
    b.set_link(1, buf_len + 64); // 越出缓冲区
    let buf = b.encode(b.offset_of(0));

    let err = parse_strict(&buf).unwrap_err();
    assert_eq!(
        err,
        ChainError::OutOfBounds {
            at: off_second as usize,
            target: buf_len + 64,
        }
    );
    assert_eq!(err.position(), off_second as usize);
}

/// 越界跳转：next 恰好等于缓冲区长度（越界一字节也算）。
#[test]
fn out_of_bounds_at_exact_end() {
    let mut b = ChainBuilder::new();
    b.add(b"only");
    let off = b.offset_of(0);
    let len = b.encode_linear().len() as u32;
    b.set_link(0, len);
    let buf = b.encode(off);

    let err = parse_strict(&buf).unwrap_err();
    assert_eq!(
        err,
        ChainError::OutOfBounds {
            at: off as usize,
            target: len,
        }
    );
}

/// 越界跳转：next 指入头部区域（偏移 0）。
#[test]
fn out_of_bounds_into_header() {
    let mut b = ChainBuilder::new();
    b.add(b"only");
    let off = b.offset_of(0);
    b.set_link(0, 0);
    let buf = b.encode(off);

    let err = parse_strict(&buf).unwrap_err();
    assert_eq!(
        err,
        ChainError::OutOfBounds {
            at: off as usize,
            target: 0,
        }
    );
}

/// 非法 head：head 字段越界，错误位置为 head 字段偏移（8）。
#[test]
fn out_of_bounds_head() {
    let mut b = ChainBuilder::new();
    b.add(b"only");
    let buf = b.encode(4096);

    let err = parse_strict(&buf).unwrap_err();
    assert_eq!(
        err,
        ChainError::OutOfBounds {
            at: cursor_chain::format::HEAD_FIELD_OFFSET,
            target: 4096,
        }
    );
}

/// 未对齐跳转：next 非 8 字节对齐，错误位置为含该链接的节点。
#[test]
fn misaligned_detected_at_exact_node() {
    let mut b = ChainBuilder::new();
    b.add(b"aa");
    b.add(b"bb");
    let off_first = b.offset_of(0);
    let off_second = b.offset_of(1);
    b.set_link(0, off_second + 2); // 未对齐
    let buf = b.encode(off_first);

    let err = parse_strict(&buf).unwrap_err();
    assert_eq!(
        err,
        ChainError::Misaligned {
            at: off_first as usize,
            target: off_second + 2,
        }
    );
    assert_eq!(err.position(), off_first as usize);
}

/// 缺失终点：缓冲区在第二个节点载荷中间被截断。
#[test]
fn missing_terminator_truncated_payload() {
    let mut b = ChainBuilder::new();
    b.add(b"first-node");
    b.add(b"second-node-payload");
    let off_second = b.offset_of(1) as usize;
    let mut buf = b.encode_linear();
    buf.truncate(off_second + 8 + 5); // 载荷只保留 5 字节

    let err = parse_strict(&buf).unwrap_err();
    assert_eq!(err, ChainError::MissingTerminator { at: off_second });
    assert_eq!(err.position(), off_second);
}

/// 缺失终点：第二个节点头部不完整（只有 next，没有 len）。
#[test]
fn missing_terminator_truncated_node_header() {
    let mut b = ChainBuilder::new();
    b.add(b"aaaa");
    b.add(b"bbbb");
    let off_second = b.offset_of(1) as usize;
    let mut buf = b.encode_linear();
    buf.truncate(off_second + 4);

    let err = parse_strict(&buf).unwrap_err();
    assert_eq!(err, ChainError::MissingTerminator { at: off_second });
}

/// 缺失终点：next 指向界内但剩余字节不足一个节点头。
#[test]
fn missing_terminator_near_end() {
    let mut b = ChainBuilder::new();
    b.add(b"only");
    let off = b.offset_of(0) as usize;
    let mut buf = b.encode_linear();
    buf.truncate(buf.len() - 4); // 截去尾部填充，使缓冲区长度非 8 对齐
    let target = buf.len() - 4; // 8 对齐、界内，但只剩 4 字节，不足节点头
    assert_eq!(target % 8, 0);
    cursor_chain::format::write_u32(&mut buf, off, target as u32);

    let err = parse_strict(&buf).unwrap_err();
    assert_eq!(err, ChainError::MissingTerminator { at: target });
}

/// 头部错误：缓冲区不足 16 字节。
#[test]
fn truncated_header() {
    let buf = vec![0u8; 10];
    let err = parse_strict(&buf).unwrap_err();
    assert_eq!(err, ChainError::TruncatedHeader { at: 10 });
    assert_eq!(err.position(), 10);
}

/// 头部错误：magic 不匹配。
#[test]
fn bad_magic() {
    let mut buf = encode_linear(&[b"x"]);
    buf[0] = b'X';
    let err = parse_strict(&buf).unwrap_err();
    assert_eq!(err, ChainError::BadMagic { at: 0 });
}

/// 头部错误：版本不支持。
#[test]
fn unsupported_version() {
    let mut buf = encode_linear(&[b"x"]);
    buf[4] = 99;
    let err = parse_strict(&buf).unwrap_err();
    assert_eq!(err, ChainError::UnsupportedVersion { at: 4, version: 99 });
}

/// 错误类别判定辅助。
#[test]
fn chain_fault_classification() {
    assert!(ChainError::Loop { at: 0, target: 0 }.is_chain_fault());
    assert!(ChainError::OutOfBounds { at: 0, target: 0 }.is_chain_fault());
    assert!(ChainError::Misaligned { at: 0, target: 0 }.is_chain_fault());
    assert!(ChainError::MissingTerminator { at: 0 }.is_chain_fault());
    assert!(!ChainError::BadMagic { at: 0 }.is_chain_fault());
}
