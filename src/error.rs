//! 解析错误类型。所有错误都携带精确的字节位置。

use crate::format::{self, HeaderError};
use std::fmt;

/// 游标链解析错误。
///
/// 位置约定（`position()` 返回值）：
/// - 头部错误：出错字段的字节偏移。
/// - 链接错误（回环/越界/未对齐）：包含该非法 `next` 字段的节点起始偏移；
///   若非法链接来自头部 `head` 字段，则为 `HEAD_FIELD_OFFSET`（8）。
/// - 缺失终点：遍历需要继续读取、但数据已耗尽的字节偏移
///   （即下一个节点本应开始的位置）。
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum ChainError {
    /// 缓冲区不足一个完整头部。
    TruncatedHeader { at: usize },
    /// magic 不匹配。
    BadMagic { at: usize },
    /// 不支持的格式版本。
    UnsupportedVersion { at: usize, version: u8 },
    /// 回环：`at` 节点的 `next` 指向已访问过的 `target`。
    Loop { at: usize, target: u32 },
    /// 越界跳转：`at` 节点的 `next` 指向缓冲区外或头部区域。
    OutOfBounds { at: usize, target: u32 },
    /// 未对齐跳转：`at` 节点的 `next` 不是 8 字节对齐。
    Misaligned { at: usize, target: u32 },
    /// 缺失终点：在 `at` 处数据耗尽，始终未遇到 TERMINATOR。
    MissingTerminator { at: usize },
}

impl ChainError {
    /// 错误的精确字节位置。
    pub fn position(&self) -> usize {
        match *self {
            ChainError::TruncatedHeader { at }
            | ChainError::BadMagic { at }
            | ChainError::UnsupportedVersion { at, .. }
            | ChainError::Loop { at, .. }
            | ChainError::OutOfBounds { at, .. }
            | ChainError::Misaligned { at, .. }
            | ChainError::MissingTerminator { at } => at,
        }
    }

    /// 是否为链结构错误（回环/越界/未对齐/缺失终点）。
    pub fn is_chain_fault(&self) -> bool {
        matches!(
            self,
            ChainError::Loop { .. }
                | ChainError::OutOfBounds { .. }
                | ChainError::Misaligned { .. }
                | ChainError::MissingTerminator { .. }
        )
    }
}

impl From<HeaderError> for ChainError {
    fn from(e: HeaderError) -> Self {
        match e {
            HeaderError::Truncated { at } => ChainError::TruncatedHeader { at },
            HeaderError::BadMagic { at } => ChainError::BadMagic { at },
            HeaderError::UnsupportedVersion { at, version } => {
                ChainError::UnsupportedVersion { at, version }
            }
        }
    }
}

impl fmt::Display for ChainError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match *self {
            ChainError::TruncatedHeader { at } => {
                write!(
                    f,
                    "头部截断：缓冲区在 {at} 处结束，不足 {} 字节",
                    format::HEADER_LEN
                )
            }
            ChainError::BadMagic { at } => write!(f, "magic 不匹配（位置 {at}）"),
            ChainError::UnsupportedVersion { at, version } => {
                write!(f, "不支持的版本 {version}（位置 {at}）")
            }
            ChainError::Loop { at, target } => {
                write!(f, "回环：节点 {at} 的 next 指向已访问的 {target}")
            }
            ChainError::OutOfBounds { at, target } => {
                write!(f, "越界跳转：节点 {at} 的 next 指向界外 {target}")
            }
            ChainError::Misaligned { at, target } => {
                write!(f, "未对齐跳转：节点 {at} 的 next={target} 非 8 字节对齐")
            }
            ChainError::MissingTerminator { at } => {
                write!(f, "缺失终点：数据在 {at} 处耗尽，未遇到 TERMINATOR")
            }
        }
    }
}

impl std::error::Error for ChainError {}
