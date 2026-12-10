# cursor-chain

二进制游标链解析器。链由 16 字节头部与若干节点组成，节点通过 `next`
绝对偏移串联，以 `TERMINATOR`（`u32::MAX`）哨兵收尾。格式详见
[docs/FORMAT.md](docs/FORMAT.md)。

## 双模式解析

- **快速模式**（`walk_fast` / `parse_fast`）：吞吐优先，仅做内存安全必需的
  边界检查，不跟踪已访问节点。仅用于可信输入；遇回环会无限遍历。
- **严格模式**（`walk_strict` / `parse_strict`）：在快速模式基础上检测
  回环、越界跳转、未对齐跳转与缺失终点，错误携带精确字节位置。

## 严格模式错误语义

| 错误 | 含义 | `position()` 返回 |
| --- | --- | --- |
| `Loop` | 节点的 `next` 指向已访问节点 | 含该非法链接的节点偏移 |
| `OutOfBounds` | `next` 指向缓冲区外或头部区域 | 含该非法链接的节点偏移 |
| `Misaligned` | `next` 非 8 字节对齐 | 含该非法链接的节点偏移 |
| `MissingTerminator` | 数据耗尽仍未遇到 TERMINATOR | 下一个节点本应开始的偏移 |

非法链接来自头部 `head` 字段时，位置为 `HEAD_FIELD_OFFSET`（8）。
严格模式的额外内存仅为 `buf.len() / 64` 字节的访问位图，载荷零拷贝。

## 使用

```rust
use cursor_chain::{encode_linear, parse_strict, ChainError};

let buf = encode_linear(&[b"alpha", b"beta", b"gamma"]);
let nodes = parse_strict(&buf).unwrap();
assert_eq!(nodes.len(), 3);
assert_eq!(nodes[1].payload, b"beta");

// 构造回环：C 的 next 指回 B
let mut b = cursor_chain::ChainBuilder::new();
b.add(b"a");
b.add(b"b");
b.add(b"c");
let off_b = b.offset_of(1);
let off_c = b.offset_of(2);
b.set_link(2, off_b);
let err = parse_strict(&b.encode(b.offset_of(0))).unwrap_err();
assert_eq!(err, ChainError::Loop { at: off_c as usize, target: off_b });
```

## 验证

```bash
cargo test                              # 25 项正确性/模型测试
cargo clippy --all-targets -- -D warnings
cargo run --release --bin chainbench    # 吞吐与内存基准
```

`chainbench` 默认 200 万节点（约 46 MiB 缓冲区），预热 1 轮后做 15 轮
配对计时，以逐轮损耗中位数为准，可用 `CHAIN_NODES`、`CHAIN_ROUNDS`
调整，`CHAIN_VERBOSE=1` 打印每轮明细。本机发布模式多次结果：

| 指标 | 结果 | 目标 |
| --- | ---: | ---: |
| 快速模式吞吐 | 215-293 M 节点/秒 | - |
| 严格模式吞吐 | 234-303 M 节点/秒 | - |
| 吞吐损耗（中位数） | -6% ~ +10% | <= 12% |
| 峰值 RSS | 48.7 MiB | <= 96 MiB |

## 实现结构

- `src/format.rs`：线格式常量、头部解析、对齐与底层读写。
- `src/encode.rs`：`ChainBuilder` 编码器，支持任意链接覆盖（含非法链）。
- `src/parse.rs`：快速/严格遍历与收集；严格模式用位图检测回环。
- `src/error.rs`：`ChainError`，全部错误携带精确字节位置。
- `src/bin/chainbench.rs`：吞吐损耗与峰值 RSS 基准。
- `tests/`：验收测试与随机模型测试（健康链 100% 读取、非法链 100%
  识别、错误位置 100% 精确）。
