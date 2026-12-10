# 20261211

Repository initialized for 20261211.

## gencache：发布批次代际缓存失效

`gencache` 将缓存失效扩展为"发布批次代际"模型：每次发布是一个新代际，
同一服务的不同批次互不干扰、可独立失效。

### 设计

- **代际命名空间**：键存储在 `(service, generation, key)` 空间内，
  同名键在不同批次共存、互不覆盖（`gencache/cache.py`）。
- **O(1) 墓碑失效**：`invalidate(service, generation)` 只记录一条墓碑，
  读路径检查墓碑即判 miss，不扫描、不触碰其他批次的任何键。
- **延后物理清扫**：墓碑代际的条目由 `Sweeper` 后台线程惰性回收，
  默认允许延后 30 秒（`sweep_defer_sec`）；内存告急时强制提前清扫。
- **内存上限**：逐条目计量 `used_bytes`，超过 64 MB 时先强制清扫
  墓碑代际，再按最旧顺序淘汰活键。

### 需求映射

| 需求 | 机制 | 验证 |
| --- | --- | --- |
| 同服务不同批次独立失效 | 代际命名空间 + 代际级墓碑 | `tests/test_invalidation.py` |
| 跨批次键污染为零 | 失效只写墓碑，不遍历键 | `test_zero_cross_batch_pollution` |
| 失效 3 秒内收敛 | 墓碑在锁内生效，读立即 miss | `test_convergence_within_3_seconds` |
| 热点 p99 ≤ 90 ms | get/put 全程 O(1)，实测 p99 ≈ 1.4 µs | `benchmarks/bench_hot_path.py` |
| 旧批次扫描可延后 30 秒 | 惰性 `sweep()` + 后台 `Sweeper` | `tests/test_sweeper.py` |
| 额外内存 ≤ 64 MB | 条目计量 + 强制清扫 + 最旧淘汰 | `tests/test_memory.py` |

### 使用

```python
from gencache import GenerationCache, Sweeper

cache = GenerationCache()          # 默认 64 MB 上限、30 秒清扫延后
gen = cache.advance_generation("svc")   # 发布新批次
cache.put("svc", "key", "value")        # 写入当前代际
cache.get("svc", "key")                 # 读当前代际
cache.invalidate("svc", gen)            # 独立失效该批次，立即收敛

with Sweeper(cache):               # 后台惰性回收旧批次内存
    ...
```

### 验证

```bash
python3 -m unittest discover -s tests   # 16 个测试
python3 benchmarks/bench_hot_path.py    # 热点 p99 基准
```
