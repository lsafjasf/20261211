# LSMGuard：摘要损坏安全的 LSM 点查

面向不可变 SSTable 的点查实现。Bloom/稀疏索引等摘要只作为加速结构，
**不是存在性的最终裁决者**。摘要丢失、截断、校验失败或双副本均损坏时，
查询改用数据块内自校验的首键索引定位；数据本身损坏时抛出
`DataCorruptionError`，绝不把“无法确认”伪装成“不存在”。

## 需求映射

| 要求 | 实现 | 验收证据 |
| --- | --- | --- |
| 假阴性为 0 | 摘要损坏自动回退到权威数据块；数据损坏失败关闭 | 16 个单元/注入测试；门禁中 5 个场景假阴性均为 0 |
| 健康摘要命中率 100% | 健康副本走表级 Bloom、块 Bloom 和稀疏索引 | `healthy_summary_hit_rate=1.0`，已有键 Bloom 阳性率 `1.0` |
| 点查 p99 ≤ 120 ms | 固定 64 KiB 块；损坏时仅做 `O(log blocks)` 块头二分，不扫描全表 | 健康 0.56 ms；单副本损坏 0.61 ms；双副本损坏 0.67 ms；重建并发 3.62 ms |
| 重建额外 CPU ≤ 20% | 后台修复线程按 18% 单核比例限速 | 实测 18.04% |
| 重建额外空间 ≤ 15% | 8 bit/key Bloom、紧凑索引、双副本 | 摘要 209,092 B / 数据 3,866,688 B = 5.41% |
| 读内存 ≤ 512 MiB | 所有 SSTable 共享一个显式 `ReadBudget`；按块 `pread`，不映射/加载整表 | 引擎读峰值 0.16 MiB；进程 RSS 峰值 33.7 MiB |

以上数据来自 `python3 validate_slo.py`，机器可读报告见
[`artifacts/lsm-summary-slo.json`](artifacts/lsm-summary-slo.json)。

## 快速使用

无需第三方依赖，Python 3.10+：

```python
from lsmguard import EngineOptions, LSMEngine

with LSMEngine("/data/db", EngineOptions(auto_repair=True)) as db:
    db.put(b"user:1", b"alice")
    db.flush()
    assert db.get(b"user:1") == b"alice"
    assert db.get(b"missing") is None
```

`get()` 的三种结果语义：

- 返回 `bytes`：记录存在；
- 返回 `None`：所有可用层级已完整验证，记录或墓碑确定不存在；
- 抛 `DataCorruptionError` / `BudgetExceededError`：无法完成可靠判定，调用方不得当作 miss。

## 验证

```bash
python3 -m unittest discover -s tests -v
python3 validate_slo.py
```

测试覆盖：健康摘要、摘要 A/B 单副本损坏、双副本损坏、摘要头损坏、摘要缺失/截断、
数据块损坏、WAL 重放、原子重建、低读预算、空间预算、限速重建、全部查询 p99。

## 目录

- `lsmguard/sstable.py`：SSTable 写读、固定块定位、损坏回退。
- `lsmguard/summary.py`：双副本摘要格式、代际、CRC 与结构校验。
- `lsmguard/bloom.py`：确定性 Bloom（无假阴性，允许假阳性）。
- `lsmguard/engine.py`：memtable、WAL、点查、后台修复。
- `lsmguard/budget.py` / `metrics.py`：全局读预算、延迟分位数、CPU 限速。
- `DESIGN.md`：格式、失效模型、不变量和验收口径。
