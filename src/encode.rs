//! 游标链编码器：把节点载荷与链接关系写成二进制缓冲区。

use crate::format::{
    node_slot_len, write_u32, Header, HEADER_LEN, HEAD_FIELD_OFFSET, MAGIC, NODE_HEADER_LEN,
    TERMINATOR, VERSION,
};

/// 逐节点构建游标链。
///
/// 节点按添加顺序依次排布；默认第 i 个节点链接到第 i+1 个，
/// 最后一个节点链接到 TERMINATOR。可用 [`ChainBuilder::set_link`]
/// 覆盖任意节点的 `next`（用于构造回环、越界等非法链）。
#[derive(Debug, Default)]
pub struct ChainBuilder {
    payloads: Vec<Vec<u8>>,
    overrides: Vec<Option<u32>>,
}

impl ChainBuilder {
    pub fn new() -> Self {
        Self::default()
    }

    /// 追加一个节点，返回其索引。
    pub fn add(&mut self, payload: &[u8]) -> usize {
        self.payloads.push(payload.to_vec());
        self.overrides.push(None);
        self.payloads.len() - 1
    }

    pub fn len(&self) -> usize {
        self.payloads.len()
    }

    pub fn is_empty(&self) -> bool {
        self.payloads.is_empty()
    }

    /// 第 `index` 个节点在最终缓冲区中的绝对偏移。
    pub fn offset_of(&self, index: usize) -> u32 {
        let mut off = HEADER_LEN;
        for p in &self.payloads[..index] {
            off += node_slot_len(p.len());
        }
        off as u32
    }

    /// 覆盖第 `index` 个节点的 `next` 字段。
    pub fn set_link(&mut self, index: usize, next: u32) {
        self.overrides[index] = Some(next);
    }

    /// 第 `index` 个节点生效的 `next` 值（含默认顺序链接）。
    pub fn effective_next(&self, index: usize) -> u32 {
        if let Some(v) = self.overrides[index] {
            return v;
        }
        if index + 1 < self.payloads.len() {
            self.offset_of(index + 1)
        } else {
            TERMINATOR
        }
    }

    /// 编码为缓冲区，`head` 为首节点绝对偏移（或 TERMINATOR 表示空链）。
    pub fn encode(&self, head: u32) -> Vec<u8> {
        let total = HEADER_LEN
            + self
                .payloads
                .iter()
                .map(|p| node_slot_len(p.len()))
                .sum::<usize>();
        let mut buf = vec![0u8; total];
        buf[0..4].copy_from_slice(&MAGIC);
        buf[4] = VERSION;
        write_u32(&mut buf, HEAD_FIELD_OFFSET, head);
        write_u32(&mut buf, 12, self.payloads.len() as u32);

        let mut off = HEADER_LEN;
        for (i, payload) in self.payloads.iter().enumerate() {
            write_u32(&mut buf, off, self.effective_next(i));
            write_u32(&mut buf, off + 4, payload.len() as u32);
            buf[off + NODE_HEADER_LEN..off + NODE_HEADER_LEN + payload.len()]
                .copy_from_slice(payload);
            off += node_slot_len(payload.len());
        }
        debug_assert_eq!(off, total);
        buf
    }

    /// 编码一条健康线性链（head 指向第一个节点）。
    pub fn encode_linear(&self) -> Vec<u8> {
        let head = if self.payloads.is_empty() {
            TERMINATOR
        } else {
            self.offset_of(0)
        };
        self.encode(head)
    }
}

/// 便捷函数：编码一条健康线性链。
pub fn encode_linear(payloads: &[&[u8]]) -> Vec<u8> {
    let mut b = ChainBuilder::new();
    for p in payloads {
        b.add(p);
    }
    b.encode_linear()
}

/// 从缓冲区读取头部（编码侧测试辅助）。
pub fn header_of(buf: &[u8]) -> Header {
    crate::format::parse_header(buf).expect("valid header")
}
