# LSM 启动孤儿文件区分模式设计

## 1. 目标与验收映射

本次需求要求 LSM 启动时能够区分三类文件，并满足可量化 SLO：

| 需求 | 设计机制 | 自动证据 |
| --- | --- | --- |
| 正确识别活跃文件 | 以 `CURRENT -> 当前 MANIFEST` 为权威活动集合，叠加 `LOCK/CURRENT/MANIFEST-*/OPTIONS-*` 命名保护和 `flock` | 精确分类计数；回收后逐个 `Lstat` 活动引用 |
| 识别失败上传半成品 | 上传日志终态、心跳超时、临时后缀与老化宽限期联合判定 | 2,600/13,000 个混合场景计数门禁 |
| 识别历史保留文件 | `history/retention.json` 的 `retain_until` 边界；未登记历史路径保守挂起 | 保留文件回收后仍存在；过期文件进入计划 |
| 误删活跃文件为零 | 白名单删除资格、扫描计划与回收二次校验、protected set、大小/inode 校验、根目录 containment、咨询锁 | 安全测试、篡改计划测试、端到端审计 |
| 5 分钟释放 90% 可回收空间 | 扫描即生成 JSONL 计划；固定 worker 池并发 unlink；记录首次达到 90% 的时间 | `reclaim_90_percent`、`reclaim_90_within_5m` |
| 启动不超过 20 秒 | 单次流式元数据遍历、worker 池、有界 channel、不读取文件内容、不物化全量列表 | `startup_within_20s`，默认场景约 6 ms |
| 扫描 I/O 增量不超过 10% | 基线与增强扫描执行相同全量元数据遍历；增强部分只增加紧凑策略日志读取和分类 | `scan_io_overhead_within_10pct`，默认比率 1.0326 |
| RSS 不超过 256 MB | 批次/有界队列/流式计划/聚合计数；25 ms 采样 `VmRSS` | `rss_within_256mb`，默认峰值约 10.9 MiB |

## 2. 目录与事实源

参考实现使用如下可映射到真实 LSM 的目录约定：

```text
<db-root>/
  CURRENT                         # 内容为当前 MANIFEST 文件名
  LOCK                            # 启动/回收期间持有 EX 锁
  MANIFEST-000001                 # JSON 参考清单：active_files/wal_files/metadata
  MANIFEST-000000                 # 历史 manifest，按命名规则保护
  WAL-000001.log                  # manifest 引用的活跃 WAL
  data/000000.sst                 # manifest 引用的活跃 SST
  upload-staging/
    upload-journal.json           # 上传会话状态、路径、时间、错误
    up-000001.part                # 日志记录的失败分片
    000005.stage                  # 无日志但老化的暂存文件
    recent-000000.part            # 宽限期内的新临时文件
  history/
    retention.json                # 历史文件保留截止时间
    retained/000000.sst           # 保留窗口内
    expired/000000.sst            # 保留窗口外
  orphan-table-000000.sst         # 无引用 LSM 文件，unknown_hold
  active-link.sst -> data/...     # 符号链接不跟随，保守挂起
  .orphan-state/
    orphan-plan-*.jsonl           # 流式删除计划，扫描时跳过
```

真实引擎接入时，只需把 `LoadReferences` 中的 JSON manifest 适配为现有二进制
MANIFEST/VersionEdit 解码结果；分类器和回收器不依赖具体清单编码。

## 3. 分类状态机

分类按“安全优先级”顺序执行，先证明受保护，再判断可回收：

```text
path
  ├─ .orphan-state/**                         -> internal_state（跳过）
  ├─ 在 current manifest active set            -> active
  ├─ 匹配 CURRENT/LOCK/MANIFEST-*/OPTIONS-*   -> active
  ├─ 在 retention index
  │    ├─ retain_until >= now                 -> history_retained
  │    └─ retain_until < now                  -> history_expired（eligible）
  ├─ 在 upload journal
  │    ├─ failed/error/aborted/canceled        -> failed_upload（eligible）
  │    ├─ uploading 且心跳超时                  -> failed_upload（eligible）
  │    ├─ uploading 且心跳新鲜                  -> upload_in_progress（保护）
  │    └─ completed/unknown                    -> unknown_hold
  ├─ 临时上传后缀且老化超过 grace              -> failed_upload（eligible）
  ├─ 临时上传后缀但仍在 grace 内               -> upload_in_progress（保护）
  ├─ history/archive/retention 下未登记       -> unknown_hold
  ├─ symlink                                  -> unknown_hold
  ├─ 未引用 .sst/.ldb/.log/.wal               -> unknown_hold
  └─ 其他                                      -> unknown_hold
```

时间边界采用闭区间：`retain_until == now` 仍视为保留；上传心跳超时条件为
`now - updated_at > StaleUploadAfter`，默认 5 分钟。无日志临时文件默认有
30 秒宽限期，避免删除正在创建的文件。

`unknown_hold` 是刻意设计：孤儿模式的目标不是“删除所有无引用文件”，而是在启动时
把高置信度半成品和过期策略文件安全回收；无法证明来源的 LSM 文件留给 manifest
恢复、人工审计或后续版本处理。

## 4. 启动扫描流程

`OpenStartup` 的顺序为：

1. 规范化配置并获取 `<root>/LOCK` 的非阻塞排他 `flock`。
2. 读取 `CURRENT`，校验其必须是 `MANIFEST-<digits>` 且不含路径分隔符。
3. 读取并解析当前 manifest，构造活动路径集合；所有路径经 `NormalizeRel`
   限制在 Root 内。
4. 合并 `retention.json` 与上传日志的可选事实源。
5. 创建 `.orphan-state/orphan-plan-*.jsonl`。
6. `filepath.WalkDir` 单次遍历目录；遍历器负责目录结构和背压，文件任务进入
   有界 channel，多个 worker 执行 `Lstat` 和分类。
7. 每个可回收条目立即序列化为一行计划并批量 flush；聚合器用 atomic/mutex
   维护计数、字节数和每类最多 32 个样本。
8. 关闭并 fsync 计划，返回 `ScanReport`；启动时间只覆盖扫描，不等待后台删除。

扫描器不读取 SST/WAL 内容，因此不会把大块数据带入页缓存或 Go 堆。`os.ReadDir`
式遍历由 `WalkDir` 分批处理，worker 队列深度默认 `ScanWorkers * 8`，内存占用
与文件总数无关，只与 worker、队列和有界样本有关。

## 5. 安全回收与 90% 检查点

回收器逐行读取 JSONL，使用固定 worker 池执行。每个条目在删除前通过：

1. 计划类别必须是 `failed_upload` 或 `history_expired`。
2. 路径不得位于 `References.ProtectedPaths(now)`。
3. `JoinRoot` 必须确认路径仍在 Root 内。
4. `Lstat` 得到的必须是普通文件，不能是目录或符号链接。
5. 若计划记录了 size/inode，当前元数据必须匹配，防止扫描后路径被替换。
6. 检查 context 截止时间，然后调用 `os.Remove`。

成功删除后按实际 `info.Size()` 累计释放字节；当
`released_bytes / eligible_bytes >= 0.90` 时，通过 atomic CAS 记录唯一的
`thresholdAt`。`ReclaimReport.TimeToThreshold` 从回收开始计时。默认回收超时为
5 分钟；CLI/库可覆盖。计划重复执行时，已不存在的文件计入
`AlreadyAbsentFiles/Bytes`，不会报错。

回收完成后，验收器执行第二次分类扫描，并对所有 manifest 活动路径和未到期保留
路径做 `Lstat` 审计。这使“误删活跃文件为零”从设计约束变成测试门禁。

## 6. I/O 与 RSS 预算

I/O 对比不是只看进程 `/proc/self/io`（元数据 `stat/getdents` 在该容器中不会
稳定体现在 `read_bytes`），而是使用透明的逻辑 I/O 当量：

```text
scan_io_bytes = stat_calls * 4096
              + directory_entries * 64
              + directory_name_bytes
              + metadata_read_bytes
```

基线模拟现有 LSM 启动已经必须做的全量目录发现：同样遍历、`Lstat` 全部条目并
读取 `CURRENT/MANIFEST`。增强模式只额外读取保留索引和上传日志。因此默认场景
比率为 `1.0326`，2 万文件压力场景为 `1.0341`，均低于 `1.10`。原始计数器同时
保存在报告的 `io.baseline` 和 `io.orphan` 中。

RSS 通过后台每 25 ms 读取 `/proc/self/status` 的 `VmRSS` 取峰值；库本身使用
流式计划、64 KiB 计划缓冲、有界 job channel 和少量样本。默认 4,312 文件场景
峰值约 10.9 MiB，19,524 文件场景约 15.2 MiB，远低于 256 MiB。

## 7. 验收与扩展

- `go test ./...`：分类边界、路径逃逸、锁互斥、计划篡改、幂等回收和小型端到端
  SLO 门禁。
- `go test -race ./...`：扫描/回收并发路径。
- `go run ./cmd/orphan-acceptance`：生成默认确定性场景并写
  `artifacts/orphan-acceptance-report.json`；任一门禁失败退出码为 1。
- 大规模或真实磁盘验收可调整 `--active/--failed/--expired/--file-bytes/--workers`。

生产集成还应注意：真实上传系统可能有远端 multipart 状态，日志应在上传器状态
转换时原子写入；回收器删除本地半成品前可先查询对象存储会话状态，但本参考实现
已用终态日志、心跳超时和宽限期覆盖崩溃/失败窗口。若要求跨机或容器共享锁，可把
`FileLock` 替换为 etcd/consul/文件锁的等价租约，分类与计划安全门无需改变。
