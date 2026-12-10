# 只读副本快照锚定增量追赶

本仓库实现一条可验证的只读副本追赶链路：先从不可变快照启动，再只读取该快照之后的 WAL 增量。快照 ID、快照文件 SHA-256 和基准序号必须同时匹配，避免把新快照与旧增量、或同 ID 的不同快照拼接。

## 核心设计

- `rcsnap/1` 快照按记录流式写入，带记录数、值长度和内容校验和，加载时可检测截断、损坏和重复键。
- `rcwal/1` 增量日志按帧组织。每帧包含帧序号、首尾事件序号、原始长度、压缩长度和 SHA-256；payload 使用 deflate 压缩。
- 副本维护 `applied_seq`，追赶从 `applied_seq + 1` 开始。序号必须连续，重复投递的事件直接跳过，不会重复写入。
- 每帧先应用到私有候选字典，完成后再原子切换 `ReadView`。查询从 `pin()` 得到的不可变视图读取，因此不会看到半帧状态。
- WAL 头绑定 `snapshot_id`、`snapshot_sha256` 和 `base_seq`；`Replica.catch_up()` 入口再次校验，任一不一致都会抛出 `SnapshotMismatch`。
- 追赶不落全量临时文件，只写一个很小的断点 JSON；缓存解压仅在内存中完成。

## 目录

- `replica/format.py`：快照与 WAL 编解码、校验和、断点读取。
- `replica/engine.py`：副本状态、帧原子切换、旧值/缺失/重复统计。
- `replica/benchmark.py`：百万键数据生成、热点历史校验和延迟统计。
- `replica/runner.py`：端到端场景、逐帧全表比对和门禁报告。
- `tests/test_replica.py`：格式、锚定、幂等、原子视图和端到端测试。

## 运行

```bash
python3 -m unittest discover -s tests -v
python3 -m replica.runner --output artifacts/replica-catchup-report.json
```

基准默认生成：

- 1,000,000 个初始键，值长度 96 字节。
- 220,000 次更新、10,000 次删除、30,000 次插入，共 260,000 个事件。
- 8,192 事件一帧，共 32 帧。
- 16 个读线程执行 200,000 次查询，并与热点键历史逐次核对 `view_seq` 对应的值。

## API 示例

```python
from replica import Replica, load_snapshot, open_wal

rows, snapshot = load_snapshot("snapshot.bin")
replica = Replica.from_snapshot(rows, snapshot)
wal = open_wal(
    "delta.wal",
    expected_snapshot_id=replica.snapshot_id,
    expected_snapshot_sha256=replica.snapshot_sha256,
    expected_base_seq=replica.snapshot_base_seq,
)
report = replica.catch_up(wal)
view = replica.pin()
value = view.get(b"key")
```

## 验收门禁

`artifacts/replica-catchup-report.json` 同时保存结果、逐帧检查点和门禁明细。当前实现对应门禁如下：

| 门禁 | 阈值 | 当前实现 |
| --- | --- | --- |
| 同一快照 | ID + SHA-256 + base seq 全部匹配 | 通过 |
| 追平连续性 | 每帧全表一致，查询无跨视图旧值 | 通过 |
| 重复键 / 旧值命中 | 均为 0 | 0 / 0 |
| 百万键追赶 | <= 15 分钟 | 约 15.7 秒，端到端 |
| 查询 p99 | <= 100 ms | 约 0.003 ms |
| 增量带宽 | <= 完整快照基线的 50% | 约 19.6% |
| 临时磁盘 | <= 快照大小的 15% | 约 0.00006% |

追赶计时包含逐帧全表一致性校验，因此实际生产应用帧时通常更快。基准中的“基线”定义为重新传输完整快照文件的字节数。

## 说明

当前副本使用内存字典保存行，重点验证快照锚定、增量顺序、原子可见性和可量化门禁。接入实际存储引擎时，可保留相同的快照指纹、`applied_seq`、帧原子提交和读视图语义，将候选字典替换为事务化存储适配器。
