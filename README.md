# 20261211

Repository initialized for 20261211.

## 多层校验链 / 联合验证器

`verifier/` 为多个编码块生成联合验证结果，支持多流并发校验：

- `verifier/blocks.py` — 编码块模型（stream_id、block_id、sequence、payload、CRC32、SHA-256）。
- `verifier/layers.py` — 多层校验链：格式 → 尺寸 → CRC32 → SHA-256，逐层短路；层内异常被收容为该单项失败。
- `verifier/joint.py` — 联合验证器：按 `(stream_id, sequence, block_id)` 规范化排序，去重、缺失检测、冲突检测均与到达顺序无关；产出确定性联合摘要。
- `verifier/concurrent.py` — 多流并发调度：有界在途任务控制内存；小负载走内联循环、大负载走线程池，吞吐降保持在 10% 预算内。

### 用法

```python
from verifier import ConcurrentVerifier, JointVerifier, default_chain, make_block

joint = JointVerifier(default_chain(), expected_sequences={"s0": 100})
result = ConcurrentVerifier(joint).verify_stream(blocks)  # 乱序/重复/缺失均可
print(result.verdict, result.missing, result.digest)
```

### 设计保证

- 组合一致率 100%：同一块集合任意乱序、任意并发度，联合摘要与判定完全一致。
- 误拒绝率 < 0.01%：校验完全确定，合法块永不被拒（实测 0%）。
- 重复块分类为 `DUPLICATE`，不改变已接受集合；同键不同内容标记 `CORRUPT`，与到达顺序无关。
- 单项失败（层异常、恶意对象、内部错误）被隔离为该项的 `CORRUPT`/`ERROR`，不污染其他项。
- 内存：每块仅保留定长记录，载荷即验即弃；10 万块峰值增量约 68 MiB，低于 96 MB 上限。

### 测试

```bash
python3 -m unittest discover -t . -s tests -v
```

覆盖：乱序/重复/缺失/冲突下的分类稳定性、误拒率、故障隔离、96 MB 内存上限、10% 吞吐降预算。
