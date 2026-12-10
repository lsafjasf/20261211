# 稀疏索引读取：多级页索引单调性检查与局部隔离

面向只追加、按键有序的 KV 数据文件，提供带 CRC 校验的稀疏索引读取。
每个数据块在索引中只保存一条首键指针；索引自身组织为多级页结构，
加载与读取时执行页内、跨层、全局叶节点三重单调性检查。
故障（CRC 错误、块内乱序、不完整尾段）只隔离所在块的键区间，
健康块的查询不受影响。

## 目录结构

- `sparse_index/codec.py`：定长整数、长度前缀键、CRC32 等二进制工具。
- `sparse_index/datafile.py`：数据块帧格式、块内单调性检查、只追加写入器。
- `sparse_index/reader.py`：全文件扫描，区分健康块与三类故障并生成检疫区间。
- `sparse_index/index.py`：多级页索引的构建、落盘、加载、单调性校验与页路由。
- `sparse_index/baseline.py`：单级扁平稀疏索引基线，用于量化扫描量开销。
- `sparse_index/engine.py`：查询引擎，串联页路由、块定位与局部隔离。
- `sparse_index/builder.py`：高层构建流水线（校验 → 落盘 → 扫描 → 建索引）。
- `tests/`：13 个 `unittest` 用例，覆盖正确性、故障注入与全部预算指标。
- `benchmark.py`：在 20 万条记录上输出实测指标。
- `demo.py`：健康读取与 CRC 故障局部隔离的端到端演示。

## 磁盘格式

数据块帧：`magic(4) version(1) flags(1) record_count(4) payload_len(4)
first_key(2+n) prev_crc(4) payload crc32(4)`，CRC 覆盖整帧头部与负载。

索引页：`magic(4) version(1) level(1) payload_len(4) payload_crc(4)
payload frame_crc(4)`。叶页负载为稀疏条目（首键、字节偏移、块 ID），
内部页负载为路由分隔符与子页 ID；索引文件末尾追加自描述 trailer，
记录根页、页数、条目数、fanout 等元信息并自带双重 CRC。

## 单调性检查

- 叶页：首键严格递增，跨页全局有序。
- 内部页：首分隔符为负无穷，其余分隔符严格递增。
- 跨层：每个分隔符必须等于对应子树最左叶条目的首键。
- 数据块：块内记录键严格递增，且头部首键与负载首条记录一致。

任一项不满足都会抛出明确的 `IndexMonotonicityError` 或
`MonotonicityViolationError`，并将影响范围限制在最小键区间内。

## 局部隔离语义

扫描结果为每个故障块生成 `Fault(lower_key, upper_key, reason)`：

- 下界取可抢救的块首键，上界取下一个健康块的首键（尾段上界为无穷）。
- 查询先经多级页路由到候选块；仅当键落入该块故障区间时抛
   `KeyInFaultySegmentError`，并将检疫信息写入 `*.quarantine.json`。
- 不完整尾段在截断处终止，不影响任何此前的健康块。

## 验收指标（实测）

`python3 benchmark.py` 在 20 万条记录、64 条/块（3125 个稀疏条目、
两级 57 页）上的实测结果：

| 指标 | 预算 | 实测 |
| --- | --- | --- |
| 健康块命中率 | 100% | 100% |
| 错误区间定位准确率 | 100% | 100% |
| 查询 p99 延迟 | ≤ 100 ms | 约 0.01 ms |
| 索引扫描量增量（对比单级基线） | ≤ 15% | < 1% |
| 索引磁盘占用 / 数据文件 | ≤ 5% | 约 1.3% |

自适应 fanout 取 `ceil(sqrt(N))`（上限 1024），保证树高最多两级、
每次查询最多触碰两页，因此扫描量相对单级基线几乎无增量。

## 运行方式

```bash
python3 -m unittest tests.test_functional tests.test_acceptance -v
python3 benchmark.py
python3 demo.py
```

仅依赖 Python 3.10+ 标准库，无需第三方包。
