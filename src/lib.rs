//! # cursor-chain
//!
//! 二进制游标链解析器。链由头部与若干节点组成，节点通过 `next`
//! 绝对偏移串联，以 TERMINATOR 哨兵收尾。
//!
//! 提供两种遍历模式：
//!
//! - 快速模式（walk_fast / parse_fast）：吞吐优先，仅做内存安全
//!   必需的边界检查，仅用于可信输入。
//! - 严格模式（walk_strict / parse_strict）：在快速模式基础上
//!   检测回环、越界跳转、未对齐跳转与缺失终点，错误携带精确字节位置。
//!   额外内存开销仅为 buf.len() / 64 字节的访问位图。

pub mod encode;
pub mod error;
pub mod format;
pub mod parse;

pub use encode::{encode_linear, ChainBuilder};
pub use error::ChainError;
pub use format::{HEADER_LEN, TERMINATOR};
pub use parse::{parse_fast, parse_strict, walk_fast, walk_strict, Node};
