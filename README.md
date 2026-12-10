# version-store

一个基于不可变段（segment）和 MVCC 序列号的版本存储原型。它提供跨层、长快照迭代器：迭代器固定一个不可变 manifest，期间写入、删除和后台 compaction 都可继续执行。

## 核心语义

- **一致性快照**：`Store::snapshot()` 冻结写缓冲并固定当前 manifest，返回的快照序列号在生命周期内不变。
- **可复用快照**：快照句柄可克隆，可从同一快照创建多个独立迭代器；租约在最后一个句柄释放时注销。
- **跨层归并**：迭代器同时归并 L0 和深层段；同一 key 只输出一次，按可见序列号选择最新版本，墓碑会遮蔽旧值。
- **非阻塞压缩**：compaction 在状态锁外归并段，最后短暂持锁原子替换 manifest；旧迭代器继续持有旧 manifest。
- **删除可并行**：删除写入墓碑，不影响已固定快照；后续快照立即看到删除结果。
- **快照 TTL**：默认且最长保留 `10 分钟`；超过 TTL 后迭代器返回 `None`，不再输出数据。`Store::maintain()` 可清理过期租约计数。
- **后台压缩**：段数量达到阈值时由后台线程触发，合并全部层并只保留每个 key 的最新版本。

## 使用

```rust
use version_store::{Config, Store};

let store = Store::new(Config::default());
store.put("k1", "v1");
store.put("k2", "v2");

let snapshot = store.snapshot();
store.put("k1", "v1-new");
store.delete("k2");
store.compact_now(); // 不会阻塞或改变 snapshot

let rows: Vec<_> = snapshot.iter().collect();
assert_eq!(rows.len(), 2);
```

也可直接调用 `store.scan()` 获取一个以当前清单为边界的惰性迭代器。迭代项类型为 `(Arc<[u8]>, Arc<[u8]>)`。

## 验证

```bash
cargo test
cargo clippy --all-targets -- -D warnings
cargo run --release --bin verify
```

测试覆盖快照隔离、墓碑、多层去重、随机模型对照、并发删除/压缩、TTL 上限和压缩回收率。

`verify` 默认使用 25 万 key、三段时间线（跨 L0/L1）和 30 轮全量迭代，并检查零遗漏、零重复、p99、RSS 与压缩率。可通过 `VERIFY_KEYS` 和 `VERIFY_ROUNDS` 调整数据量。

本机发布模式结果：

| 指标 | 结果 | 目标 |
| --- | ---: | ---: |
| 全量迭代 p99 | 88.49 ms | <= 200 ms |
| 进程 RSS | 184.4 MiB | <= 512 MiB |
| 校验行数 | 7,500,000 | 零遗漏/重复 |
| 压缩回收率 | 66.67% | >= 25% |
| 后台压缩回收率 | 75.00% | >= 25% |

## 实现结构

- `src/store.rs`：写缓冲、序列号、不可变 manifest、快照租约和后台线程。
- `src/iterator.rs`：跨段游标归并、版本可见性判断、key 去重和 TTL 停止。
- `src/compaction.rs`：全层最新版本合并、并发新段保留和原子清单切换。
- `tests/`：正确性、并发、随机模型和压缩回归测试。

当前实现是内存版原型，未包含磁盘 WAL/SST 持久化；压缩和快照语义可直接映射到持久化段实现。
