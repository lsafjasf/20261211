# 热点执行单元运行中 CPU 亲和迁移

## 结论

本方案把**逻辑身份**与**CPU 放置**彻底拆开：

- `unit_id` 是热点执行单元的唯一逻辑身份，决定请求会话路由和缓存分片归属；
- `cpu_mask` 只是该单元的放置属性，可以在运行中变更；
- 迁移只执行一次受控的“排空 -> `sched_setaffinity` -> 校验”交接，
  不改写会话表、不迁移/重建缓存、不更换缓存 owner。

因此迁移后请求仍落在同一个 `unit_id` 上，缓存仍由同一个分片对象持有；
CPU 亲和变化对上层会话与缓存语义不可见。

## 需求与硬门禁

| 指标 | 硬门禁 | 统计口径 |
| --- | --- | --- |
| 迁移成功率 | 100% | 已接纳迁移请求中，最终 `sched_getaffinity` 校验通过的比例 |
| p99 延迟升幅 | <= 15% | 迁移窗口 p99 相对同流量无迁移基线的升幅 |
| 额外 CPU | <= 10% | 迁移控制/系统调用 CPU / 基线请求 CPU |
| 调度延后 | <= 60 s | 迁移请求入队到亲和切换开始的最长等待 |
| RSS 增长 | <= 64 MiB | 迁移窗口峰值 RSS 相对迁移前稳定态 |
| 会话归属变化 | 0 | `session_id -> unit_id` 映射在迁移前后不一致的次数 |
| 缓存归属变化 | 0 | `cache_shard -> owner_unit_id` 或 owner token 变化的次数 |
| 请求失败 | 0 | 迁移窗口内因迁移导致的失败/重试耗尽请求数 |

“成功”只统计最终校验通过的结果。一次 `sched_setaffinity` 失败会回滚到
旧 mask 并重试，不把失败尝试计入成功；所有已接纳迁移最终必须成功。

## 身份不变量

1. **会话粘滞**：`Session(session_id, unit_id, cache_shard_id)` 在创建后
   不可变。路由层先按 `session_id` 找 `unit_id`，再读取该单元当前
   `cpu_mask`；CPU 变化不会触发会话重绑。
2. **缓存归属**：每个缓存分片创建时绑定唯一 `owner_unit_id` 和
   `ownership_token`。迁移不复制、不清空、不重哈希缓存，也不修改这两个
   字段；单元继续通过同一分片对象访问缓存。
3. **单执行上下文**：同一 `unit_id` 在任意时刻只有一个执行上下文。交接
   时先停止新请求进入，排空在途请求，再切换亲和；不存在两个 CPU 同时
   执行同一单元并并发写缓存。
4. **身份摘要**：每次迁移前后计算
   `(会话映射, 缓存 owner, ownership_token, 缓存内容摘要)`，只有摘要完全
   相等才允许提交迁移成功。

## 迁移状态机

```text
IDLE
  -> REQUESTED        记录 unit_id、目标 mask、T0、deadline=T0+60s
  -> DEFERRED         等待低负载窗口（默认 in_flight=0 且队列为空）
  -> DRAINING         deadline 到达或窗口合适：停止接纳新请求，排空在途
  -> SWITCHING        sched_setaffinity(tid, target_mask)
  -> VERIFYING        sched_getaffinity(tid) == target_mask 且身份摘要不变
  -> IDLE             记录成功、放置 epoch + 1

任一步失败 -> ROLLBACK: 恢复旧 mask、恢复接纳 -> 重新进入 REQUESTED
```

### 60 秒延后策略

- 迁移请求入队后不立即抢占请求路径，而是等待一个无在途请求、无排队
  请求、无缓存写屏障的边界。
- 若 60 秒内始终没有自然窗口，则在 deadline 处进入强制排空：停止接纳
  新请求，只等待已在途请求完成，然后切换。服务时间远小于 60 秒，因此
  实际切换点只比 deadline 多一个很小的排空尾部。
- 延后只影响放置动作的时机，不影响会话/缓存归属；等待期间请求继续由
  原单元服务。

### 系统调用与回滚

- 目标 mask 必须非空且是进程允许 CPU 集合的子集；预检失败时选择最近的
  合法目标，而不是让迁移失败。
- `sched_setaffinity` 抛错时立即用旧 mask 回滚并重试；重试仍无法定位到
  合法 CPU 时保留旧放置继续服务，迁移请求保持 pending，不产生半迁移。
- 每个单元串行迁移；不同单元可以并行，但目标 CPU 选择会避开正在被
  其他迁移独占的目标。

## SLO 预算

| 环节 | 预算 | 说明 |
| --- | --- | --- |
| 延后等待 | <= 60 s | 不进入请求关键路径 |
| 排空尾部 | p99 <= 5 ms | 只排空单个单元在途请求 |
| 亲和切换 | <= 1 ms | 一次 `sched_setaffinity` 系统调用 |
| 校验 | <= 1 ms | `sched_getaffinity` + 身份摘要 |
| 单次迁移 CPU | <= 3 ms | 控制器、系统调用、校验合计 |
| 迁移频率 | <= 1 次/单元/10 s | 避免控制面抖动 |
| 每单元迁移缓冲 | 固定 128 条 | 有界环形记录，避免 RSS 增长 |

按上述预算，单次迁移对前台 p99 的影响远低于 15%，迁移 CPU 相对请求
CPU 通常低于 1%；缓存与映射不复制，RSS 增长只来自有界迁移台账。

## 可观测性与止损

指标：

- `hotunit_affinity_migration_requests_total`
- `hotunit_affinity_migration_success_total`（必须等于 requests）
- `hotunit_affinity_migration_failure_total`（必须恒为 0）
- `hotunit_affinity_migration_defer_seconds`（max <= 60）
- `hotunit_session_rebind_total` / `hotunit_cache_owner_change_total`
  （必须恒为 0）
- `hotunit_request_latency_p99_ms`、`process_resident_memory_bytes`
- `hotunit_migration_cpu_seconds_total`

止损规则：

1. 任一成功校验失败、身份摘要不一致或会话/缓存归属变化：立即停止该单元
   后续迁移，保留当前放置，自动回滚本轮批次。
2. 迁移窗口 p99 升幅 > 15% 连续两个 1 分钟窗口：暂停迁移并回到原放置。
3. 额外 CPU > 10% 或延后 > 60 秒：停止新迁移请求，排空已有迁移。
4. RSS 增长 > 64 MiB：停止迁移并保留现场，排查台账/缓存是否泄漏。

## 灰度与验收

1. **基线（T-24h）**：采集无迁移窗口的成功率、p99、CPU、RSS。
2. **单单元预演**：空闲单元迁移 + 回切，验证身份摘要和系统调用。
3. **1% 热点单元**：覆盖完整高峰，迁移成功率必须 100%。
4. **5% -> 25% -> 50% -> 100%**：每批独立观察 30 分钟，上一批 PASS
   才放行下一批；任何一批出现归属变化立即停止。
5. **全量后 60 分钟**：确认 p99、CPU、RSS 和延后均未越限。

验收由 `tools/affinity_migration_gate.py` 执行：它读取运行时指标或
`artifacts/affinity-migration-report.json`，对上述硬门禁逐项输出
PASS/FAIL；任一 FAIL 退出码非零。`python3 -m unittest discover -s tests`
覆盖身份不变量、60 秒延后、故障回滚和 SLO 阈值。
