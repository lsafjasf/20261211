//! 游标链遍历：快速模式与严格模式。
//!
//! 快速模式只做保证内存安全所必需的边界检查，不跟踪已访问节点，
//! 仅用于可信数据；严格模式额外检测回环、越界跳转、未对齐跳转
//! 与缺失终点，并报告精确字节位置。

use crate::error::ChainError;
use crate::format::{
    parse_header, read_u32, ALIGN, HEADER_LEN, HEAD_FIELD_OFFSET, NODE_HEADER_LEN, TERMINATOR,
};

/// 遍历中访问到的一个节点（载荷为零拷贝切片）。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Node<'a> {
    /// 节点在缓冲区中的绝对偏移。
    pub offset: usize,
    /// 节点的 `next` 原始值。
    pub next: u32,
    /// 节点载荷。
    pub payload: &'a [u8],
}

/// 已访问节点偏移位图，占内存为 `buf.len() / 64` 字节。
struct Visited {
    words: Vec<u64>,
}

impl Visited {
    fn new(buf_len: usize) -> Self {
        let slots = buf_len / ALIGN + 1;
        Visited {
            words: vec![0u64; slots / 64 + 1],
        }
    }

    /// 标记槽位；返回 `true` 表示此前已访问（即回环）。
    #[inline]
    fn mark_visited(&mut self, pos: usize) -> bool {
        let slot = pos / ALIGN;
        let mask = 1u64 << (slot % 64);
        let word = &mut self.words[slot / 64];
        let seen = *word & mask != 0;
        *word |= mask;
        seen
    }
}

/// 校验链接目标的合法性（严格模式）。返回目标偏移。
///
/// 检查顺序固定：先对齐，后边界——同一非法值的报错类别由此确定。
/// 边界检查用一次回绕减法同时覆盖下界（头部区域）与上界。
/// 热路径只有一次合并分支；错误分类在不走的冷路径里完成。
#[inline]
fn check_target(buf_len: usize, link_at: usize, target: u32) -> Result<usize, ChainError> {
    let pos = target as usize;
    let misaligned = !pos.is_multiple_of(ALIGN);
    let out_of_bounds = pos.wrapping_sub(HEADER_LEN) >= buf_len - HEADER_LEN;
    if misaligned | out_of_bounds {
        return Err(if misaligned {
            ChainError::Misaligned {
                at: link_at,
                target,
            }
        } else {
            ChainError::OutOfBounds {
                at: link_at,
                target,
            }
        });
    }
    Ok(pos)
}

/// 读取 `pos` 处节点的头部与载荷；数据耗尽时报告缺失终点。
#[inline]
fn read_node(buf: &[u8], pos: usize) -> Result<(u32, &[u8]), ChainError> {
    let next = read_u32(buf, pos).ok_or(ChainError::MissingTerminator { at: pos })?;
    let len = read_u32(buf, pos + 4).ok_or(ChainError::MissingTerminator { at: pos })? as usize;
    let start = pos + NODE_HEADER_LEN;
    let end = start
        .checked_add(len)
        .ok_or(ChainError::MissingTerminator { at: pos })?;
    let payload = buf
        .get(start..end)
        .ok_or(ChainError::MissingTerminator { at: pos })?;
    Ok((next, payload))
}

/// 严格模式遍历：对每个节点调用 `f`，返回节点数。
///
/// 检测回环、越界跳转、未对齐跳转与缺失终点，错误携带精确位置。
pub fn walk_strict<'a, F: FnMut(Node<'a>)>(buf: &'a [u8], mut f: F) -> Result<usize, ChainError> {
    let header = parse_header(buf)?;
    let mut visited = Visited::new(buf.len());
    let mut link_at = HEAD_FIELD_OFFSET;
    let mut target = header.head;
    let mut count = 0usize;

    while target != TERMINATOR {
        let pos = check_target(buf.len(), link_at, target)?;
        if visited.mark_visited(pos) {
            return Err(ChainError::Loop {
                at: link_at,
                target,
            });
        }
        let (next, payload) = read_node(buf, pos)?;
        f(Node {
            offset: pos,
            next,
            payload,
        });
        count += 1;
        link_at = pos;
        target = next;
    }
    Ok(count)
}

/// 快速模式遍历：仅做内存安全必需的边界检查，不检测回环。
///
/// 仅用于可信输入；非法链可能返回不精确的错误或（遇回环时）无限遍历。
pub fn walk_fast<'a, F: FnMut(Node<'a>)>(buf: &'a [u8], mut f: F) -> Result<usize, ChainError> {
    let header = parse_header(buf)?;
    let mut target = header.head;
    let mut count = 0usize;

    while target != TERMINATOR {
        let pos = target as usize;
        let (next, payload) = read_node(buf, pos)?;
        f(Node {
            offset: pos,
            next,
            payload,
        });
        count += 1;
        target = next;
    }
    Ok(count)
}

/// 严格模式解析，收集全部节点。
pub fn parse_strict(buf: &[u8]) -> Result<Vec<Node<'_>>, ChainError> {
    let mut nodes = Vec::new();
    walk_strict(buf, |n| nodes.push(n))?;
    Ok(nodes)
}

/// 快速模式解析，收集全部节点。
pub fn parse_fast(buf: &[u8]) -> Result<Vec<Node<'_>>, ChainError> {
    let mut nodes = Vec::new();
    walk_fast(buf, |n| nodes.push(n))?;
    Ok(nodes)
}
