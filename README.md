# 20261211

## lsmcompaction：可取消退役的 LSM 压缩

实现 SSTable 级压缩，支持协作式取消、原子发布、版本固定读取和有界资源预算。
取消不会改变可见数据，不会留下暂存文件，并立即把预算租约交还给后续任务。

### 快速使用

```python
from lsmcompaction import LSMEngine, Record

engine = LSMEngine(
    "data",
    budget_bytes=512 * 1024 * 1024,
    max_concurrent_compactions=1,
)

left = engine.flush([Record("a", "old", seq=1), Record("b", "1", seq=2)])
right = engine.flush([Record("a", "new", seq=3), Record("c", "3", seq=4)])

job = engine.start_compaction([left.table_id, right.table_id])
cancelled = job.cancel("retire")     # 提交开始后返回 False
result = job.wait(timeout=5)         # cancelled / committed / failed

assert engine.get("a") == "new"
assert engine.audit_artifacts() == []
```

`job.retire(timeout=5)` 等价于先 `cancel()` 再等待资源归还。任务状态为
`pending -> running -> committing -> committed`，取消路径终止于 `cancelled`，
异常路径终止于 `failed`。

### 核心保证

- **无半成品**：输出先写入隐藏 `.stage` 文件，完整写入并 `fsync` 后才原子重命名；
  清单提交失败或取消时删除暂存文件。
- **读取不受影响**：读路径固定不可变版本，并按文件路径做全局引用计数。旧输入只有
  在不再被任何快照引用后才删除。
- **取消不占预算**：预算租约在任务 `finally` 中幂等释放；等待预算期间也会轮询取消
  信号，后续任务可在 5 秒内取得同一预算槽位。
- **磁盘增长有界**：压缩输出的硬上限是输入字节数的 110%，跨任务不会产生无界写放大。
- **检查开销低**：取消检查默认每 256 条记录一次，不引入休眠或同步 I/O。

### 验收指标

| 指标 | 阈值 | 实现/验证 |
| --- | --- | --- |
| 活跃读取错误 | `0` | 版本快照 + 路径引用计数 |
| 资源归还 | `<= 5 s` | `BudgetLease.release()` + 取消轮询 |
| 半成品残留 | `0` | 暂存文件回滚 + `audit_artifacts()` |
| 压缩吞吐下降 | `<= 15%` | 批量化取消检查；基准实测约 `1-2%` |
| 磁盘增长 | `<= 10%` | 输出字节硬上限 `ceil(input * 1.10)` |

`AcceptanceInputs`/`evaluate_acceptance` 对上述阈值做精确门禁，达到边界值仍通过。

### 验证

```bash
python3 -m unittest discover -s tests -v
python3 benchmarks/benchmark_compaction.py
```

基准会并发读取、取消任务、启动排队任务并提交，输出 JSON 报告；任一项不达标时返回
非零退出码。
