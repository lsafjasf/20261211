# WAL GenFence 设计文档

## 1. 目标与不变量

本项目为单节点 WAL 写入者增加代际围栏，用于在线迁移、文件系统切换和崩溃恢复后的新旧写入者隔离。
需要同时满足：

1. Fence 边界之后，任何持有旧代 Token 的提交都不得追加为可见 Data 帧。
2. 同一幂等键的顺序重试和并发重试只能得到同一个 LSN；WAL 中只能有一条数据记录。
3. Fence 从进入拒写状态到新代发布的窗口在验收环境中远小于 500 ms；端到端生效时限为 2 s。
4. 围栏和代际检查的稳态开销足够小，使围栏模式吞吐不低于同配置基线的 85%。
5. 所有返回成功的 Ack 都对应已经 `Write` 并 `Sync` 的 WAL 字节；重启和撕裂尾恢复后可逐键找回。

系统不把“拒绝旧代请求”当作数据丢失：被拒绝的调用没有 Ack，调用方应使用新代 `Writer` 重试。
Fence 之前已经 Ack 的旧代记录仍是合法历史，必须保留并可回放；围栏只阻止边界之后的旧代提交。

## 2. 磁盘格式

活动段为 `wal-000001.log`。每个帧由 64 字节定长头、变长 body 和 4 字节 CRC32C 组成：

```text
magic[8] = "WALFENCE"
version  = 1
type     = 1 Data | 2 Fence
generation uint64
lsn        uint64，跨 Data/Fence 单调递增
writer_id_len uint16
key_len       uint32
payload_len   uint32
header_crc    CRC32C(header[0:56])
body          writer_id | key | payload
record_crc    CRC32C(header + body)
```

Data 帧携带写入者、幂等键和业务 payload；Fence 帧携带目标新代和原因，其 LSN 就是边界 LSN。
`generation.json` 是便于运维和诊断的代际清单，包含当前代、边界 LSN、原因和更新时间；
恢复时以 WAL 中的 Fence 帧为权威，避免元数据 rename 与 WAL 写入之间的窗口造成回退。

元数据更新使用临时文件、`Sync`、原子 `rename` 和目录 `Sync`。WAL 数据批次同样在 `Sync`
成功后才完成请求，因此进程崩溃不会把未持久化批次报告为成功。

## 3. 提交与组提交路径

`Store.Commit` 的快路径为：

1. 校验 Token、幂等键和 payload 大小。
2. 在 `stateMu.RLock` 下读取当前代和 phase，并登记活跃 Commit WaitGroup。
3. Token 代际不匹配返回 `ErrStaleGeneration`；phase 为 fencing 返回 `ErrFenceInProgress`。
4. 查询 `(writerID, key)` 去重表；已完成则返回原 Ack，inflight 则共享完成事件。
5. 将 `commitCall` 放入有界 channel，等待 committer 关闭 `done`。

单个 committer goroutine 拥有 WAL 文件和 `nextLSN`。它把短时间内到达的调用收集为 batch，
默认 CLI 使用 500 µs 等待窗或 512 条上限。每个 batch：

- 再次用当前代过滤调用；边界后到达的旧 Token 直接完成 `ErrStaleGeneration`，不编码帧。
- 顺序分配 LSN 并编码全部合法帧。
- 一次 `file.Write` 写入连续字节，再一次 `file.Sync`。
- fsync 成功后写入去重表并关闭各调用的 `done`；失败则向该批所有调用返回错误。

组提交把慢盘上的多次 fsync 合并为一次，是吞吐达标 的关键；代际判断只是内存读和 map 查询，
不在每个请求上增加文件锁或额外 fsync。

## 4. Fence 状态机与线性化边界

状态只有 `active` 和 `fencing`。`Fence` 由 `fenceMu` 串行化：

1. 在状态锁内读取 `oldGeneration`，计算 `newGeneration=old+1`，将 phase 置为 `fencing`，
   记录 `startedAt`。此时新到提交立即收到可重试的 `ErrFenceInProgress`。
2. 向 committer 发送 `fenceCall`。committer 先 flush 当前 batch，保证该批 Data 帧位于
   Fence 帧之前。
3. committer 分配边界 LSN，编码并追加 Fence 帧，执行 `Sync`。
4. 写 `generation.json`（即使元数据失败，也不回退 WAL 已确立的新代）。
5. 在状态锁内发布 `generation=newGeneration`、`phase=active` 和 `fenceBoundary=LSN`。
6. 返回 `RejectWindowMS=effective-startedAt`。

线性化顺序由 committer 单线程和 WAL 字节顺序共同保证：

```text
Data batch(旧代, 边界前) -> fsync -> Fence(newGen, boundaryLSN) -> fsync -> publish newGen
                                                                      -> Data(新代)
```

在步骤 1 后已经通过准入检查但尚未入队的旧调用，若在 Fence 帧之后才被 committer 处理，
会在 batch 编码前因 `token.Generation != currentGeneration` 被拒绝。这样不会出现“Fence 后
仍追加旧代帧”的竞争窗口。被拒调用没有 Ack，调用方 renew 后可安全重试；幂等键还能防止
客户端超时重试造成重复效果。

## 5. 恢复与崩溃语义

`Open` 首先扫描 `wal-*.log`：

- 读到完整帧时校验头 CRC 和整帧 CRC，复制 payload，并记录 `validEnd`。
- 帧头或 body 只读到部分字节时，判定为撕裂尾；将文件 truncate 到最后一个完整帧边界并 fsync。
- magic、版本、长度上限或 CRC 在非尾部位置错误时返回 `ErrCorruptWAL`，不静默跳过可能的已确认记录。
- 回放 Fence 帧恢复最大代际和边界 LSN；回放 Data 帧重建 `(writer,key)->Ack(LSN,gen)`。

测试中的 `TestTornTailIsTruncatedAndPriorWritesSurvive` 和 CLI recovery scenario 会在正常关闭后
追加一段不完整帧，再重新 Open，验证 25/200/1000 条前置记录全部可用，且截断后新写入和二次重启正常。

真实断电与进程崩溃的差异：本参考实现用进程关闭和人为撕裂尾验证格式恢复；成功 Ack 仅在批次
`fsync` 后返回，因此不依赖进程是否仍存活。若宿主机或文件系统违反 `fsync` 持久性，需要副本和
quorum 补足，这是单节点实现的明确边界。

## 6. SLO 验收如何映射题目

`cmd/walfence-check` 生成 `artifacts/walfence-report.json`，每个 Gate 都有 actual 和 passed：

| 题目阈值 | 观测方式 |
| --- | --- |
| 旧代可见写为零 | 12 轮 fence 后重开 WAL，按帧顺序检查最后一个 Fence 之后的 Data 代际 |
| 重复确认为零 | 12 轮 × 16 个旧 Writer 的 3840 个新旧探测必须全部失败；200 键 × 3 重试和 24 组 8 并发同键不得增加 WAL 帧或改变 LSN |
| 围栏 ≤ 2 s | 记录每轮 `FenceResult.FenceLatencyMS`，门禁取最大值 ≤ 2000 |
| 拒写窗口 ≤ 500 ms | 从进入 fencing 到发布新代的 `RejectWindowMS` 最大值 ≤ 500 |
| 吞吐 ≥ 基线 85% | 相同记录数/并发/payload 下，gen1 baseline 与一次 fence 后 gen2 guarded 的 TPS 比值 ≥ 0.85 |
| 耐久不丢失 | 每个负载关闭后重开并逐键比较 payload；campaign/recovery 使用期望 map 统计 missing |

最终默认报告中的结果为：ratio `0.9971`，baseline `13959.8 writes/s`，guarded
`13918.7 writes/s`；12 轮最大 fence/reject 窗口 `0.475 ms`，3840 次旧代/重复探测零成功；
所有正确性和恢复门禁为 0 异常。
在工作区慢盘上运行 `-quick` 时最大窗口约 `12.3 ms`，仍远低于 500 ms。

## 7. 失败模式与处理

- **Fence 时磁盘 fsync 变慢**：当前批次和 Fence 帧串行等待，拒写窗口包含该延迟；门禁使用真实
  磁盘测量。生产可给 Fence 设置 deadline，并在超时时保持 fencing、让客户端快速重试，而不是发布
  未持久化的新代。
- **Fence 元数据写失败**：WAL Fence 帧已 fsync，恢复以 WAL 为准；当前实现仍发布新代并在
  `FenceResult.MetadataError` 中保留错误。运维应检查磁盘和目录权限，下一次 Fence 会重写清单。
- **调用方超时但提交已入批**：调用方可能收到 context deadline，但 committer 仍会持久化并完成；
  客户端必须使用同一幂等键重试，去重表返回同一 LSN。
- **同键跨 WriterID**：去重键包含 WriterID；若业务要求全局请求 ID，应由调用方保证 WriterID
  与请求命名空间一致，或在 Store 外使用全局唯一键。
- **中间 WAL 损坏**：恢复明确失败，避免把损坏日志误判为尾部并丢失已确认数据；需要从备份/副本恢复。
- **长时间运行去重表增长**：参考实现保留全部键到进程生命周期并在重启时从 WAL 重建；生产可在
  段裁剪或快照后增加有界 dedup LRU/持久化索引，但不能删除仍可能被旧客户端重试的键。

## 8. 灰度与运行手册

1. 先以 shadow 模式运行 `go test ./...` 和 `go run ./cmd/walfence-check -quick`，确认环境磁盘的
   fsync 延迟和报告门禁。
2. 部署新写入者时保留旧进程一段时间，但协调器在迁移开始调用 `Fence`；旧进程的后续提交会收到
   `ErrStaleGeneration`，应停止并改用新 Token。
3. 迁移期间允许最多 500 ms 的 `ErrFenceInProgress/ErrStaleGeneration`；客户端使用指数退避和
   同一幂等键重试，不要为被拒请求生成新的业务键。
4. 迁移后执行 `Open` 重启或读取 `Generation()`，确认所有新 Writer 获取新代；检查报告中的
   `old_generation_visible_writes`、`persistent_lost_records` 和 `clean_reopen_ok`。
5. 回滚时不应把旧代进程重新连到已包含 Fence 帧的目录；旧进程必须升级为能读取当前代的新写入者，
   或从迁移前备份恢复目录。Fence 本身不删除旧数据，回滚应用层只需让客户端 renew。

## 9. 后续生产化

- 增加 Prometheus 指标：`walfence_committed_total`、`walfence_rejected_stale_total`、
  `walfence_rejected_switching_total`、`walfence_fence_window_ms`、`walfence_batch_size`、
  `walfence_fsync_seconds`。
- 支持多 segment 轮转、按已快照 LSN 裁剪和 dedup 索引持久化。
- 接入故障注入：`fsync` 延迟、进程 kill -9、磁盘只读、目录 rename 失败和并发重复 Fence。
- 在多副本 WAL 中把 Fence 作为复制日志中的特殊提交，并要求 quorum 持久化后再发布新代。

