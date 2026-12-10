//! 随机模型测试：健康链 100% 读取、非法链 100% 识别、错误位置 100% 精确。

use cursor_chain::format::{align_up, read_u32, write_u32, HEADER_LEN, NODE_HEADER_LEN};
use cursor_chain::{parse_strict, ChainBuilder, ChainError, TERMINATOR};

/// xorshift64* 伪随机数发生器（确定性，免外部依赖）。
struct Rng(u64);

impl Rng {
    fn new(seed: u64) -> Self {
        Rng(seed | 1)
    }

    fn next(&mut self) -> u64 {
        let mut x = self.0;
        x ^= x >> 12;
        x ^= x << 25;
        x ^= x >> 27;
        self.0 = x;
        x.wrapping_mul(0x2545_F491_4F6C_DD1D)
    }

    fn below(&mut self, n: u64) -> u64 {
        self.next() % n
    }
}

/// 按布局顺序扫描缓冲区，返回第 `index` 个节点的绝对偏移。
fn node_offset_of(buf: &[u8], index: usize) -> usize {
    let mut off = HEADER_LEN;
    for _ in 0..index {
        let len = read_u32(buf, off + 4).expect("node len") as usize;
        off += NODE_HEADER_LEN + align_up(len);
    }
    off
}

/// 覆写 `off` 处节点的 next 字段。
fn write_next(buf: &mut [u8], off: usize, next: u32) {
    write_u32(buf, off, next);
}

/// 按随机遍历顺序构建一条健康链：节点布局顺序固定，
/// 链接按排列串联（含前向/后向跳转），末尾 TERMINATOR。
/// 返回 (缓冲区, 遍历顺序, 各节点载荷)。
fn build_valid_chain(rng: &mut Rng, nodes: usize) -> (Vec<u8>, Vec<usize>, Vec<Vec<u8>>) {
    let mut payloads: Vec<Vec<u8>> = Vec::with_capacity(nodes);
    for i in 0..nodes {
        let len = rng.below(65) as usize;
        payloads.push(vec![(i % 256) as u8; len]);
    }
    let mut order: Vec<usize> = (0..nodes).collect();
    for i in (1..nodes).rev() {
        let j = rng.below(i as u64 + 1) as usize;
        order.swap(i, j);
    }
    let mut b = ChainBuilder::new();
    for p in &payloads {
        b.add(p);
    }
    for w in 0..nodes {
        let next = if w + 1 == nodes {
            TERMINATOR
        } else {
            b.offset_of(order[w + 1])
        };
        b.set_link(order[w], next);
    }
    let head = if nodes == 0 {
        TERMINATOR
    } else {
        b.offset_of(order[0])
    };
    (b.encode(head), order, payloads)
}

/// 健康链：严格模式必须完整、按序读出全部节点。
#[test]
fn valid_chains_read_fully() {
    let mut rng = Rng::new(0xC0FF_EE01);
    for case in 0..300 {
        let nodes = rng.below(40) as usize;
        let (buf, order, payloads) = build_valid_chain(&mut rng, nodes);
        let parsed = parse_strict(&buf).unwrap_or_else(|e| {
            panic!("case {case}: healthy chain rejected: {e}");
        });
        assert_eq!(parsed.len(), nodes, "case {case}: node count");
        for (w, node) in parsed.iter().enumerate() {
            let idx = order[w];
            assert_eq!(
                node.payload,
                payloads[idx].as_slice(),
                "case {case}: payload"
            );
        }
    }
}

/// 注入回环：路径上第 k 个节点的 next 改指路径上第 j 个节点（j <= k）。
#[test]
fn injected_loops_detected_precisely() {
    let mut rng = Rng::new(0xBEEF_0001);
    for case in 0..300 {
        let nodes = 2 + rng.below(30) as usize;
        let (buf, order, _) = build_valid_chain(&mut rng, nodes);
        let k = 1 + rng.below(nodes as u64 - 1) as usize;
        let j = rng.below(k as u64 + 1) as usize;

        let mut corrupt = buf.clone();
        let off_k = node_offset_of(&corrupt, order[k]);
        let off_j = node_offset_of(&corrupt, order[j]);
        write_next(&mut corrupt, off_k, off_j as u32);

        let err = parse_strict(&corrupt).expect_err("loop must be detected");
        assert_eq!(
            err,
            ChainError::Loop {
                at: off_k,
                target: off_j as u32,
            },
            "case {case}: loop error mismatch"
        );
        assert_eq!(err.position(), off_k, "case {case}: position");
    }
}

/// 注入未对齐：路径上随机节点的 next 改为界内未对齐值。
#[test]
fn injected_misaligned_detected_precisely() {
    let mut rng = Rng::new(0xBEEF_0003);
    for case in 0..300 {
        let nodes = 1 + rng.below(30) as usize;
        let (buf, order, _) = build_valid_chain(&mut rng, nodes);
        let k = rng.below(nodes as u64) as usize;
        let off_k = node_offset_of(&buf, order[k]);
        let len = buf.len() as u32;

        // 界内对齐基址 + 1..=3 的偏移，保证未对齐。
        let base = rng.below((len / 4) as u64) as u32 * 4;
        let target = base + 1 + rng.below(3) as u32;
        let mut corrupt = buf.clone();
        write_next(&mut corrupt, off_k, target);

        let err = parse_strict(&corrupt).expect_err("misaligned must be detected");
        assert_eq!(
            err,
            ChainError::Misaligned { at: off_k, target },
            "case {case}: misaligned error mismatch"
        );
        assert_eq!(err.position(), off_k, "case {case}: position");
    }
}

/// 注入截断：在线性链最后一个节点的槽位内截断缓冲区。
/// （线性链保证路径最后节点即布局最后节点，截断不会波及其他路径节点。）
#[test]
fn injected_truncation_detected_precisely() {
    let mut rng = Rng::new(0xBEEF_0004);
    for case in 0..300 {
        let nodes = 1 + rng.below(30) as usize;
        let mut b = ChainBuilder::new();
        for i in 0..nodes {
            let len = rng.below(65) as usize;
            let payload = vec![(i % 256) as u8; len];
            b.add(&payload);
        }
        let buf = b.encode_linear();
        let off_last = node_offset_of(&buf, nodes - 1);
        let payload_len = read_u32(&buf, off_last + 4).unwrap() as usize;

        // 至少保留 1 字节节点数据，使链接目标仍在界内（界内截断才算缺失终点）。
        let cut = off_last + 1 + rng.below((NODE_HEADER_LEN - 1 + payload_len) as u64) as usize;
        let mut corrupt = buf.clone();
        corrupt.truncate(cut);

        let err = parse_strict(&corrupt).expect_err("truncation must be detected");
        assert_eq!(
            err,
            ChainError::MissingTerminator { at: off_last },
            "case {case}: truncation error mismatch"
        );
        assert_eq!(err.position(), off_last, "case {case}: position");
    }
}

/// 随机垃圾缓冲区：严格模式不得 panic，只能返回 Ok 或 Err。
#[test]
fn random_garbage_never_panics() {
    let mut rng = Rng::new(0xBEEF_0005);
    for _ in 0..500 {
        let len = rng.below(4096) as usize;
        let mut buf = vec![0u8; len];
        for b in buf.iter_mut() {
            *b = rng.next() as u8;
        }
        let _ = parse_strict(&buf);
    }
}

/// 健康链随机单字节变异：不得 panic；若成功则遍历必然完整终止。
#[test]
fn random_mutations_never_panic() {
    let mut rng = Rng::new(0xBEEF_0006);
    for _ in 0..500 {
        let nodes = 1 + rng.below(20) as usize;
        let (buf, _, _) = build_valid_chain(&mut rng, nodes);
        let mut corrupt = buf.clone();
        let pos = rng.below(corrupt.len() as u64) as usize;
        corrupt[pos] ^= 1 << rng.below(8);
        let _ = parse_strict(&corrupt);
    }
}

/// 注入越界：路径上随机节点的 next 改为越界值。
#[test]
fn injected_oob_detected_precisely() {
    let mut rng = Rng::new(0xBEEF_0002);
    for case in 0..300 {
        let nodes = 1 + rng.below(30) as usize;
        let (buf, order, _) = build_valid_chain(&mut rng, nodes);
        let k = rng.below(nodes as u64) as usize;
        let off_k = node_offset_of(&buf, order[k]);
        let len = buf.len() as u32;

        let target = match rng.below(3) {
            0 => len + 8 * rng.below(1024) as u32,
            1 => (rng.below(HEADER_LEN as u64 / 8) as u32) * 8,
            _ => (u32::MAX - 1 - rng.below(1 << 20) as u32) & !7,
        };
        let mut corrupt = buf.clone();
        write_next(&mut corrupt, off_k, target);

        let err = parse_strict(&corrupt).expect_err("oob must be detected");
        assert_eq!(
            err,
            ChainError::OutOfBounds { at: off_k, target },
            "case {case}: oob error mismatch"
        );
        assert_eq!(err.position(), off_k, "case {case}: position");
    }
}
