# LSMGuard 设计

## 1. 目标与失效模型

本实现优化点查，而不是压缩吞吐。核心约束是：**摘要元数据受损不得把已有键
变成 miss**。失效模型覆盖存储介质上的随机位翻转、截断、零长度/缺文件、
错误长度字段、索引越界、首键失序和代际错配。

不把摘要当作权威数据源，是零假阴性的结构性基础：

1. 摘要健康时只用于快速定位和排除块；
2. 任一摘要副本无法通过 CRC 或结构校验时，立即切到另一副本；
3. 两副本都不可用时，直接对数据块自校验头部做二分定位；
4. 若数据块 CRC、元数据 CRC、边界键或排序校验失败，抛出
   `DataCorruptionError`，而不是返回 `None`。

这保证“返回 `None`”只发生在所有可能包含该键的数据块已完整验证之后。
校验和针对随机损坏提供工程上的零假阴性；若威胁模型包含可任意改写文件并重算
CRC 的攻击者，应在外层增加带密钥的 MAC 或可信 Merkle 根。

## 2. SSTable 数据格式

每个 SSTable 由固定大小数据块组成，块大小默认 64 KiB：

```text
SST header (64 B)
block 0 (block_size)
block 1 (block_size)
...
block N-1 (block_size)
```

固定块使摘要损坏后仍可由 `data_offset + block_id * block_size` 直接定位，
无需依赖扁平索引或全文件扫描。

SST 头包含 magic、version、table id、记录数、块大小/数量、文件长度和 CRC。
每个块包含：

- magic、记录数、首键/尾键长度、payload 长度；
- 权威数据 CRC；
- 首键/尾键的元 CRC；
- 首键、尾键和有序记录表。

查询回退时先校验块头元 CRC，再对首键二分；命中候选块后校验完整块 CRC
并解码记录。已有键只可能位于其首键不大于目标键的最后一个块，因此二分不会
漏块。任何校验失败都会中止查询。

## 3. 摘要格式与双副本

摘要写入独立 sidecar 文件：

```text
summary file header
slot A: table Bloom + sparse block index + per-block Bloom + CRC
slot B: byte-identical copy + CRC
```

文件头和每个 slot 都有 CRC。加载时执行：

- magic/version、表 id、记录数、块数和代际一致；
- Bloom 长度、bit 数、hash 数和 magic 校验；
- 索引块 id、偏移、块大小、首尾键严格单调；
- 块记录数之和、索引区/Bloom 区无尾随字节；
- slot CRC 重算。

优先读 A；A 失败才读 B，因此正常情况下只驻留一份摘要。B 可用时状态为
`degraded`，查询仍走摘要并保持 100% 已有键命中；后台修复会恢复 A。

表级 Bloom 用于快速否定整表，块级 Bloom 用于避免读取候选块。Bloom 只可能
假阳性，不会对健康摘要中的已有键假阴性。摘要损坏后的安全性不依赖 Bloom，
而依赖上述校验和权威块回退。

## 4. 点查流程

```text
memtable
  -> newest SSTable
       -> healthy/degraded summary?
            yes: table Bloom -> block Bloom -> candidate block
            no : binary-search self-checked block headers -> candidate block
       -> record found? value / tombstone
  -> older SSTable ...
  -> definitive miss
```

墓碑与普通记录使用相同路径；新层返回墓碑时停止，不会错误回退到旧值。
数据损坏不会被解释为“本层没有”，从而避免旧值复活或已有键误报缺失。

## 5. 原子重建与预算

重建逐块流式读取 SSTable：

1. 校验并解码块；
2. 增量构建表级 Bloom、块 Bloom 和稀疏索引；
3. 写入临时摘要文件并 `fsync`；
4. `os.replace` 原子发布，再 `fsync` 目录；
5. 重新加载并完整校验新摘要后才标记为健康。

重建需要同时保留 Bloom 位图和索引，但不需要保留 SSTable 数据或全部键。
默认使用 8 bit/key；若短记录使双副本摘要接近空间上限，会按块布局估算并
自适应降到最低 2 bit/key，目标占用不超过数据文件的 12%，为 15% 硬门禁留余量。
紧凑索引只保存每块首尾键。

后台修复线程使用 `thread_time()` 计量自身 CPU，并在每个块后主动休眠，
把重建线程平均 CPU 限制为 18% 单核，为 20% 上限留余量。使用线程 CPU 而不是
进程 CPU，可避免前台查询负载让限速器过度休眠。

## 6. 读内存上限

所有 SSTable reader 共享一个 `ReadBudget`，默认 `512 MiB`。每次数据或摘要
读取都在分配前记账；摘要快照会持续占用预算，块读取为瞬时占用。超限时：

- 摘要加载失败，查询改走块头回退；
- 若连单个块都无法读入，抛 `BudgetExceededError`，不会返回 miss。

实现使用 `os.pread` 按需读取，不 mmap 整个数据文件，因此进程 RSS 不随 SSTable
大小线性增长。

## 7. 指标口径

- `false_negatives`：测试侧对已有键逐键校验的结果，不是生产环境可自证指标。
- `healthy_summary_hit_rate`：已有键由健康摘要命中数 /
  （健康摘要命中数 + 摘要本应可用却回退的命中数）。摘要不可用时的正常回退
  不计入分母；配套的 `healthy_summary_queries` 给出分母规模。
- `existing_summary_positive_rate`：已有键在摘要路径中 Bloom 阳性比例，要求 1.0。
- `p99_ms`：进程内点查延迟分位数，包含 memtable 检查、摘要/回退定位和块读取。
- `rebuild_cpu_fraction`：重建线程 CPU 时间 / 墙钟时间；上限 0.20。
- `summary_space_ratio`：重建后摘要文件字节 / SSTable 文件字节；上限 0.15。
- `read_memory`：`ReadBudget` 峰值；另记录 `/proc/self/status` 的 `VmHWM`。

## 8. 当前边界

- 这是点查优先实现；尚未实现多层 compaction，频繁 flush 会增加 SSTable 数量。
- 摘要文件布局使用 CRC32 检测偶然损坏；恶意篡改需要认证元数据。
- WAL 默认只 `flush` 到内核，不每次 `fsync`；需要掉电持久性时启用
  `EngineOptions(wal_sync=True)`。
