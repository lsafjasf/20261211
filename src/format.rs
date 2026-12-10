//! 二进制游标链的线格式（wire format）常量与底层读写。
//!
//! 布局（全部小端）：
//!
//! ```text
//! 头部（16 字节）
//!   0..4   magic = b"CCL1"
//!   4      version = 1
//!   5      flags（保留，写 0）
//!   6..8   reserved（写 0）
//!   8..12  head: u32   首节点绝对偏移，或 TERMINATOR
//!   12..16 count: u32  节点数量提示（仅信息用，解析不依赖）
//!
//! 节点（8 字节头 + 载荷，起始偏移 8 字节对齐）
//!   0..4   next: u32   下一节点绝对偏移，或 TERMINATOR
//!   4..8   len:  u32   载荷字节数
//!   8..    payload[len]，末尾补 0 到 8 字节对齐
//! ```

pub const MAGIC: [u8; 4] = *b"CCL1";
pub const VERSION: u8 = 1;
pub const HEADER_LEN: usize = 16;
pub const NODE_HEADER_LEN: usize = 8;
pub const ALIGN: usize = 8;
pub const HEAD_FIELD_OFFSET: usize = 8;

/// `next` / `head` 字段的终点哨兵值。
pub const TERMINATOR: u32 = u32::MAX;

/// 将长度向上取整到对齐边界。
#[inline]
pub const fn align_up(n: usize) -> usize {
    (n + (ALIGN - 1)) & !(ALIGN - 1)
}

/// 一个载荷为 `payload_len` 的节点占用的总字节数（含对齐填充）。
#[inline]
pub const fn node_slot_len(payload_len: usize) -> usize {
    NODE_HEADER_LEN + align_up(payload_len)
}

#[inline]
pub fn read_u32(buf: &[u8], at: usize) -> Option<u32> {
    let bytes = buf.get(at..at.checked_add(4)?)?;
    Some(u32::from_le_bytes(bytes.try_into().ok()?))
}

#[inline]
pub fn write_u32(buf: &mut [u8], at: usize, v: u32) {
    buf[at..at + 4].copy_from_slice(&v.to_le_bytes());
}

/// 已解析的缓冲区头部。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Header {
    pub flags: u8,
    pub head: u32,
    pub count_hint: u32,
}

/// 解析并校验头部（magic 与版本）。
pub fn parse_header(buf: &[u8]) -> Result<Header, HeaderError> {
    if buf.len() < HEADER_LEN {
        return Err(HeaderError::Truncated { at: buf.len() });
    }
    if buf[0..4] != MAGIC {
        return Err(HeaderError::BadMagic { at: 0 });
    }
    let version = buf[4];
    if version != VERSION {
        return Err(HeaderError::UnsupportedVersion { at: 4, version });
    }
    Ok(Header {
        flags: buf[5],
        head: read_u32(buf, HEAD_FIELD_OFFSET).expect("header len checked"),
        count_hint: read_u32(buf, 12).expect("header len checked"),
    })
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum HeaderError {
    Truncated { at: usize },
    BadMagic { at: usize },
    UnsupportedVersion { at: usize, version: u8 },
}
