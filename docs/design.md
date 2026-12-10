# 内存表在线换代设计

## 1. 目标

内存表（memtable）达到阈值后必须换代，并把旧代际交给后台落盘。旧方案在换代时
同步刷盘或等待不可变队列，导致写入出现与表数量、落盘耗时相关的长尾；落盘和换代
重叠时还容易出现“已确认写只存在于易失内存”的窗口。

本实现把**写入确认**、**代际切换**和**后台落盘**拆成三个互不等待的路径，并显式
维护以下不变量：

| 编号 | 不变量 | 实现机制 |
| --- | --- | --- |
| I1 | 写成功返回前，记录已进入持久化 WAL | 批次 `fsync` 完成后才推进 `durableSeq` 并唤醒写者 |
| I2 | 任一已确认写都能从 WAL 或完整 SST 恢复 | WAL 记录 CRC；SST 临时文件 + `fsync` + rename；WAL 按落盘水位裁剪 |
| I3 | 换代不执行文件 I/O，也不等待后台任务 | 只交换活动表指针并把旧表追加到落盘队列 |
| I4 | 读者不会看到“旧表已移除、SST 尚未安装”的缺口 | `view` 以单个原子指针同时发布内存表集合与 SST 集合 |
| I5 | 内存占用有上界 | 活动表阈值 + 不可变表预算；超预算写者等待落盘推进 |
| I6 | SST 只包含完整代际 | 后台只处理已脱离写路径的不可变表 |

性能门槛为：确认写丢失 0、写 p99 <= 120 ms、连续 1000 次换代无停顿放大、
吞吐 >= 基线 70%、单进程内存 <= 1 GB。

## 2. 结构

```text
writers
  │  assign seq + put + append WAL buffer
  ▼
writeMu ─────► active memtable ──rotate(O(1))──► immutable queue
  │                                                   │
  │ signal                                            │ one flusher
  ▼                                                   ▼
WAL pending ──batch fsync──► durableSeq          SST temp ─fsync─rename─► sst
                                  │                                      │
                                  └──── acknowledge ────────────────────┘
                                             trim WAL < flushedSeq
```

### 2.1 代际视图

```go
type view struct {
    active     *table
    immutables []*table // 新到旧
    ssts       []*sstable // 新到旧
}
```

`view` 本身不可变，更新时构造新值并用 `atomic.Pointer` 发布。读者只加载一次快照，
因此不会观察到半完成状态。写入仍由 `writeMu` 串行化，保证序号分配、表内插入和
WAL 缓冲追加处于同一临界区；临界区不包含任何磁盘操作。

### 2.2 表内数据

活动表是 `map[string]entry`，每个键保存最新序号、值和 tombstone 标记。代际一旦
变为不可变，不会再有写入；后台可以直接遍历快照生成按 key 排序的 SST。

`size` 是 key/value 载荷的近似记账，不含 Go map 的桶和对象头。实际默认预算是
256 MiB 载荷；基准使用 128 MiB。Go 进程额外开销通过 1 GB RSS 门槛整体约束。

## 3. 写入与确认

### 3.1 临界区

每次写执行：

1. 获取 `writeMu`；
2. 如果活动表达到 `MemtableBytes`，先换代；
3. 分配单调序号 `seq`；
4. 插入活动表；
5. 将带 CRC 的记录追加到 WAL 内存缓冲；
6. 释放 `writeMu`，通知 WAL worker；
7. 在条件变量上等待 `durableSeq >= seq`。

第 7 步释放锁，其他写者可以继续追加；WAL worker 会把多个等待中的记录合并为一个
批次执行一次 `fsync`，然后一次性广播。确认延迟因此由“排队 + 一次组 `fsync`”构成，
不会随换代次数增长。

### 3.2 零丢失论证

对任一返回成功的写 W：

1. 返回成功的前提是 W 所在批次的 `File.Sync()` 已成功（I1）。
2. 若进程在返回后崩溃，WAL 中的 W 是完整且 CRC 正确的记录，恢复时重放（I2）。
3. 若 W 所在代际已经落盘，则 SST 必须已经过临时文件 `fsync`、rename 和目录
   `fsync`；此时回收 WAL 才是安全的（I2）。
4. WAL 裁剪条件是该段最后序号 `lastSeq <= flushedSeq`，而 `flushedSeq` 只在前序
   代际全部成功落盘后单调推进，因此不会裁掉仍可能被读到的记录。
5. 崩溃留下的半条 WAL 只可能来自尚未确认的尾部；恢复忽略该尾部，之前所有已确认
   记录仍完整。

因此“客户端收到成功”与“记录可恢复”之间存在强制因果顺序，确认写丢失数为 0。

### 3.3 尾部与中间损坏

WAL 每条记录包含长度和 CRC32C：

- 读到 EOF 或半条记录：视为崩溃尾部，截断恢复；
- 最后一条记录完整长度但 CRC 不匹配：视为撕裂尾，忽略；
- 非尾部出现非法长度或 CRC 不匹配：返回 `ErrCorruptWAL`，拒绝静默降级；
- SST 每条记录独立 CRC；索引范围和 footer magic 在打开时校验。

## 4. 在线换代

`Rotate()` 和容量触发都走同一路径：

1. 在 `writeMu` 内创建新活动表；
2. 把旧活动表放到 `immutables` 头部；
3. 发布新 `view`；
4. 把旧表追加到 FIFO 落盘队列；
5. 立即释放 `writeMu`。

该路径没有 `open`、`write`、`fsync`、排序或压缩操作，复杂度与表大小和历史换代次数
无关。基准中 1000 次换代尾段 p95 为 0.04 ms，说明前面积压的 SST 和 WAL 段不会放大
后续换代停顿。

### 4.1 为什么 WAL 不随表换代

如果把 WAL 文件与每个内存表一一绑定，每次换代就要关闭旧文件、创建新文件，容易把
目录同步带进写路径。本实现让 WAL 只按独立大小阈值分段：

- 表换代完全不触碰 WAL 文件；
- 一个 WAL 段可覆盖多个内存表代际；
- 段记录连续的 `lastSeq`，落盘水位推进后整段删除。

这样把高频换代与低频 WAL 文件轮转解耦。

## 5. 后台落盘与内存预算

### 5.1 顺序落盘

单 worker 按换代顺序消费不可变表：

1. 排序键并生成 SST 临时文件；
2. 写稀疏索引；每 16 KiB 记录一个块起始 key/offset；
3. 文件 `fsync`；
4. rename 为最终 SST；
5. 目录 `fsync`，保证文件项持久；
6. 原子发布包含新 SST 的 `view`；
7. 推进 `flushedSeq`，裁剪不再需要的 WAL 段。

顺序 worker 让 `flushedSeq` 天然单调，也避免多个落盘任务对磁盘造成随机写竞争。
落盘失败最多重试三次；持续失败会标记引擎错误并唤醒所有等待内存预算的写者。

### 5.2 有界内存

活动表接近 `MemtableBytes` 时触发换代。不可变表总载荷超过
`MaxInMemoryBytes - MemtableBytes` 时，新写进入容量等待：

```text
writer: immutableMem > limit?
          yes -> wait(flushCond)
flusher: install SST -> immutableMem -= table.size -> broadcast
```

等待者不持有 `writeMu`，其他已入队写仍可完成确认。预算保证不可变表不会无限增长；
若后台长期慢于前台，牺牲的是新写准入而不是确认语义或内存上界。

### 5.3 1 GB 约束

实现只对载荷记账，Go 运行时、map、slice、SST 稀疏索引和 WAL 缓冲还有额外开销。
因此：

- 默认载荷预算取 256 MiB，而不是贴着 1 GB；
- 活动表默认 8 MiB，避免单个巨大 map 造成 GC 长尾；
- SST 不把值加载进内存，点查通过稀疏索引读取目标块；
- 基准对 `/proc/self/statm` 每 5 ms 采样，用进程峰值 RSS 判定。

安全上限需要按值大小、键基数、GC 策略和实际部署再次压测；实现提供的是可调预算和
可观测的 `Stats.InMemoryBytes`，而不是声称任何配置都自动满足 1 GB。

## 6. 读路径

`Get` 加载一次 `view`，依次检查：

1. 活动表；
2. 不可变表（新到旧）；
3. SST（新到旧）。

正常运行时，内存表中的序号范围晚于已落盘 SST，因此首个命中即最新值。恢复时 WAL
可能重复包含已经落盘的记录，但重复记录序号相同或更新，不会回退。

`Walk` 合并所有层的最高序号，用于恢复后逐键核验。它不参与在线写路径。

## 7. 恢复

启动顺序：

1. 扫描并校验所有 SST footer、索引范围和 entry CRC；
2. 记录最大 SST 序号，建立按 id 从新到旧的列表；
3. 按 WAL 段 id 顺序重放所有记录；
4. 取 SST/WAL 最大序号 + 1 作为新序号；
5. 用重放结果构造活动表；
6. 新开 WAL 段，裁剪已经落在 `flushedSeq` 以下的旧段。

崩溃点覆盖：

| 崩溃位置 | 恢复结果 |
| --- | --- |
| WAL 追加内存后、`fsync` 前 | 该写未确认；允许丢失 |
| 批次 `fsync` 中 | 已确认前缀保留；尾部按半条记录忽略 |
| SST 临时文件写入中 | 临时文件被忽略；WAL 仍保留 |
| SST `fsync` 后、rename 前 | 同左 |
| rename 后、WAL 裁剪前 | SST + WAL 重复，按序号合并不丢 |
| WAL 裁剪中 | 可能残留已落盘段，重放幂等 |

## 8. 性能预算

### 8.1 写 p99

组成：

```text
写 p99 = 等待 writeMu + map 插入 + WAL 追加 + 组等待 + 一次 fsync
```

其中只有组等待与磁盘有关。组提交把 N 个并发写的 `fsync` 摊销为 1 次；换代、SST
排序和 rename 都在 `writeMu` 外执行。因此 p99 不应随换代次数出现阶梯式增长。

### 8.2 吞吐 70%

换代带来的额外成本主要是：

- 后台排序和顺序写 SST；
- 每个小代际一个文件及 `fsync`；
- `view` 小对象分配；
- WAL 组提交与落盘 worker 竞争 CPU。

本基准允许吞吐降到基线的 70%。主动换代 1000 次时多轮实测 103%–129%，满足门槛。若代际极小且
换代频率远高于写入频率，文件创建与落盘元数据会成为主因；生产上应使用自适应阈值、
落盘合并或 compaction 来摊薄。

### 8.3 1000 次换代无停顿放大

换代路径是常数时间，停顿上界来自调度和 GC，而不是历史文件数量。验证同时比较
前 10% 与后 10% 换代的 p95：后段不得出现显著放大。

## 9. 验证矩阵

| 测试 | 覆盖 |
| --- | --- |
| `TestPutRotateFlushAndReopen` | 写入、删除、落盘、重启可见性 |
| `TestCrashKeepsEveryAcknowledgedWrite` | 无落盘崩溃后 WAL 恢复 |
| `TestConcurrentWritersRotationAndFlush` | 8 写者 + 换代 + 后台落盘 + 重启 |
| `TestCrashAfterWALRotationAndTrim` | 多 WAL 段、落盘、裁剪后崩溃 |
| `TestTornWALTailIsIgnored` | 半 header / 半记录尾部 |
| `TestThousandRotationsDoNotAmplifyPauses` | 1000 次换代尾延迟 |
| `cmd/memtable-bench` | p99、吞吐比、RSS、丢失数端到端门槛 |

运行：

```bash
go test ./... -count=1
go test -race ./... -count=1
go run ./cmd/memtable-bench -records 1200000 -writers 16 -rotations 1000
```

## 10. 已知边界

- 未实现 compaction：SST 数量随换代次数增长，点查会线性扫描文件列表。生产实现应
  增加分层合并和 bloom filter。
- 单落盘 worker 顺序处理，优先保证水位单调；更高吞吐可改为分区有序 worker，但需要
  额外的完成水位跟踪。
- `Walk` 会合并所有键到内存，仅用于核验/运维，不适合作为大库在线全表扫描 API。
- `fsync` 依赖底层存储兑现持久化承诺；跨机零丢失仍需复制或共识日志。
- 本仓库结果是参考实现数据，不替代同机型、同文件系统、同负载下的上线验收。
