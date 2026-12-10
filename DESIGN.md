# 旧代理下线：队列所有权分批在线转交设计

## 结论

本方案把“队列逻辑身份”和“代理进程所有权”拆开：`queue + shard` 是唯一迁移单元，
旧代理与新代理在批次交接期间同时在线；控制面按批次推进单调 `owner_epoch`，
每个分片在任意时刻只有一个可写 owner。发布端通过稳定队列入口和版本化路由继续发消息，
消费端通过同一逻辑队列继续拉取和确认，只有被移交分片出现秒级有界封口。

正确性不靠“切换时把积压全部搬完”，而靠三件事：

1. 队列日志、确认游标、在途租约、重投队列和生产幂等键进入同一份可校验的
   `HandoffManifest`，未确认记录及其 `delivery_token` 随所有权原子迁移。
2. `owner_epoch` 与路由版本双重栅栏拒绝旧 owner 的迟到写；旧代理在交接后保留
   有限的 ACK 转发/重定向角色，直到迁移租约收敛。
3. 消费端以稳定 `message_id` 做幂等处理，并把业务副作用与 checkpoint/ACK 放在
   同一事务或事务 outbox 中；即使租约超时导致重复投递，业务副作用也只生效一次。

因此系统提供的是“每条记录的有效处理恰好一次”：传输层允许 at-least-once 重投，
但幂等账本保证 `side_effect == records`、重复副作用为 0。干净路径下仿真还做到
零重投、零租约过期。

默认验收模型使用 16 个分片、每批 2 个分片、共 8 批；参考基线消费速率
`2400 records/s`，迁移期速率限制到 70%，即 `1680 records/s`。确定性百万仿真
实测追平时间 `597.53s`，最大切换窗口 `1.05s`，迁移在途租约 `1168` 个，
`1,000,000` 个副作用全部完成，丢失、重复处理调用和重投均为 0。

## 硬约束与口径

| 约束 | 阈值 | 本方案口径与验证 |
| --- | --- | --- |
| 记录不丢 | 0 条 | 已持久化日志和已接纳记录的最终 ACK 集合差集为空 |
| 恰好处理一次 | 业务副作用重复数为 0 | 消费幂等表/outbox；仿真断言 `side_effects=1,000,000` |
| 百万积压追平 | `<= 720s` | 从 T0 存在百万 backlog 到最后一条记录 ACK 的仿真时钟 |
| 单批切换窗口 | `<= 30s` | 该批首个分片封口到路由版本收敛、新 owner 可服务的最长时间 |
| 消费速率降级 | 最低可按基线 70% 规划 | 仿真固定限速 `0.7 * 2400 = 1680/s` |
| 发布/消费在线 | 不做全局停服 | 仅受影响分片短暂停止派发；其他分片和全局入口继续服务 |
| 未确认迁移 | 不等待全部 ACK | manifest 包含全部 active lease，并由新 owner 原样接管 |

“12 分钟追平”的平均速率下限是：

```text
R_required = 1,000,000 / (12 * 60) = 1,388.9 records/s
R_baseline_min = ceil(R_required / 0.70) = 1,985 records/s
```

这个最小值尚未扣除切换和处理尾延迟。若保守地为每个分片预留完整 `30s` 切换窗口和
`2s` 处理尾部，16 个均匀分片的容量要求为：

```text
available = 720 - 30 - 2 = 688s
R_baseline_required =
  1,000,000 / (0.70 * 688)
  = 2,076.4 records/s
```

因此选择 `2400 records/s` 基线仍有容量余量。真实分批中不同分片的切换窗口互不叠加：
一批只影响该批分片，其余分片继续消费；每个分片只经历一次主切换，失败回滚后的重试
由控制器单独计入 ETA 和批次门禁。

## 系统结构

```text
Producer ── idempotent publish(message_id) ──> Stable Queue Endpoint
                                                      │
                                          Route Version Watch / TTL Pull
                                                      │
Consumer <── pull/lease/deliver ──────────────── Queue Shard Cell
      │                                             │
      └─ idempotent handle + transactional ACK       ├─ durable ordered log
                                                     ├─ ack_cursor / ack_gaps
                                                     ├─ active delivery leases
                                                     ├─ requeue set
                                                     └─ producer dedup index

Control Plane / Batch Coordinator
  ├─ migration revision + owner_epoch (consensus persisted)
  ├─ batch plan, capacity ETA, gates and rollback
  └─ route version distribution

Old Owner O(shard, epoch=e) ── WAL/state replication + HandoffManifest ──> New Owner N(shard, epoch=e+1)
  └─ late ACK validate/forward / redirect during drain overlap
```

- 迁移单元是分片而不是整个代理进程；一个逻辑队列可包含多个分片，`message_id` 在
  `(queue, shard, seq)` 或全局 UUID 上唯一。
- 路由入口或客户端只保存稳定逻辑队列名和版本化路由，不把“旧代理 IP”写成永久身份。
  路由推送丢失时，客户端按短 TTL 重拉；误连旧 owner 会得到 `STALE_EPOCH` 或重定向。
- 队列日志建议放在共识复制存储、共享持久化日志或“WAL + 同步副本”上。计划内交接要求
  封口高水位之前的已接受写入均已持久化并复制；不能只复制内存态租约。
- 控制面只推进批次、epoch 和路由版本，不进入每条消息的正常处理路径；epoch 记录必须
  持久化且可由备用协调者幂等续跑。

## 分批交接状态机

每个批次包含一组互不重叠的分片。批次状态如下：

```text
PLANNED
  -> PREWARM              新 owner 建容量、订阅旧分片 WAL 和状态事件
  -> CATCHUP              持续复制 append/lease/ack/expire/requeue
  -> SEALING              旧分片停止派发新租约，等待尾日志和在途 ACK 边界
  -> EXPORT_VERIFY        生成 HandoffManifest，新 owner 校验摘要和连续性
  -> ACTIVATING           控制面提交 epoch=e+1，新 owner 原子载入清单
  -> ROUTED               路由版本收敛，新 owner 对外服务
  -> DRAIN_OLD            旧 owner 仅保留迟到 ACK 转发/只读审计
  -> RETIRED              观察窗和对账通过后下线旧代理

任何 ACTIVATING 前失败 -> ABORT: 解除封口，旧 owner 继续服务
ACTIVATING 后失败       -> 断点重试/前向恢复，禁止解封旧 epoch 制造双主
```

对应代码中的状态是 `SCHEDULED -> SEALING -> ACTIVATED -> DONE`，并由
`src/queue_handoff/protocol.py` 的 `ShardState` 和 `HandoffCoordinator` 执行
等价校验。

### 1. 预热与追平

新 owner 在不接流量的情况下订阅旧分片的有序日志和状态变更：

- 每条记录的 `seq`、生产幂等键和 payload 摘要；
- 每次 `issue_lease` 产生的 `delivery_token`、消费者、尝试次数和租约到期时间；
- 每次 ACK 导致的连续 `ack_cursor` 推进和乱序 `ack_gaps`；
- 租约过期后的 `requeue(seq, attempt+1)`。

追平门禁要求复制位点差为 0、链式摘要一致、租约数量与旧状态一致。预热流量和复制
开销放在切换窗口之外，不占用 30 秒封口预算。

### 2. 封口

控制面将该批分片标记为 `SEALING`：

- 旧 owner 不再派发新租约，也不接受该分片的新所有权写入；
- 已派发租约不强制撤销，消费者可以继续处理并 ACK；
- 生产者若在瞬间发到旧 owner，得到可重试的 `OWNER_HANDOFF`/`STALE_EPOCH`，
  携带当前路由版本；生产者使用原 `message_id` 重试，队列幂等去重；
- 记录封口时钟和高水位 `H`，等待 `(last_replicated, H]` 尾日志到达新 owner。

封口不是“等待百万积压消费完”。积压主体在迁移前和迁移中持续消费；封口只冻结该批
分片的新派发和所有权状态推进。

### 3. HandoffManifest

最终清单至少包含：

```text
queue_name, shard_id, old_epoch, new_epoch
log_digest, log_start, log_end, next_seq
ack_cursor, ack_gaps[]
requeued[(seq, attempt)]
producer_dedup[(producer_key, seq)]
leases[{seq, delivery_token, consumer_id,
        issued_tick, expires_tick, attempt, migrated}]
created_tick, checksum
```

清单使用 canonical JSON + SHA-256 校验。新 owner 采纳前验证：

- checksum 匹配；
- queue/shard 和日志边界匹配；
- 所有 lease seq 位于日志范围内且唯一；
- lease 不与已确认游标或乱序确认集合重叠；
- `next_seq` 不越界；
- 租约、重投队列和生产幂等索引是同一时刻的一致快照。

百万 ready 记录不需要逐条放进清单：它们由有序日志和 `log_end/next_seq` 表示；
清单只迁移游标、少量在途租约和幂等索引。这样清单大小由并发在途窗口决定，而不是
由百万积压量决定。

### 4. 原子激活与栅栏

校验通过后，控制面持久化 `new_epoch=old_epoch+1` 和清单引用；新 owner 在同一本地
状态事务/WAL 中载入游标、租约和幂等索引，然后开始派发。旧 owner 被标记 fenced，
其旧 epoch 的 ACK、发布或租约续约都会被拒绝。

epoch 不是本地时钟猜测：只有控制面多数派/一致性存储提交后，新 epoch 才生效。
旧 owner 恢复后必须先读取当前 epoch，丢弃旧任期并转为副本或转发节点。

### 5. 路由收敛和迟到 ACK

路由版本通过长连接 watch 推送，客户端同时保留 1s 级 TTL 轮询兜底。切换后可能仍有
消费者把 ACK 发往旧连接，因此旧代理在 drain overlap 期间保留：

- 按 `delivery_token` 校验本地保留的迁移租约；
- 将合法迟到 ACK 转发给新 owner；
- 对无法转发的请求返回 `REDIRECT_NEW_OWNER` 和新路由；
- 不接受旧 epoch 的新写入。

新 owner 对同一 `(seq, delivery_token)` 的 ACK 幂等：已连续确认或位于 `ack_gaps`
时返回 `DUPLICATE`；旧 token 不能确认新的尝试。旧代理可在所有迁移租约到期或
ACK 收敛、反向对账完成后再下线，观察窗建议不少于 30 分钟。

## 恰好一次处理语义

消息队列的投递和业务处理必须分层保证，不能把“至少一次投递”误写成“恰好一次副作用”。

### 生产端

- Producer 为每条记录生成稳定 `message_id`，重试、路由切换和连接重建都复用同一 ID。
- Queue 在 append 路径维护 `producer_dedup`；相同 producer key 返回原 `seq`，不新增日志。
- 生产成功以队列日志持久化并满足迁移期复制要求为准；切换重试不会产生两条日志。

### 队列端

- 分片日志按 `seq` 有序，`ack_cursor` 表示连续确认边界，`ack_gaps` 保存乱序已确认位。
- 每条派发记录绑定唯一 `delivery_token` 和租约到期时间；同一 seq 的新尝试使用新 token。
- 所有权切换迁移租约但不重置 `next_seq`，因此新 owner 不会把已派发记录当作新积压再发。
- 只有租约过期或消费者显式失败后，记录才进入 `requeued`，并递增 `attempt`。

### 消费端

消费者必须把业务副作用与处理去重/ checkpoint 原子化。推荐两种实现之一：

```text
BEGIN TRANSACTION;
  INSERT INTO processed_message(message_id, result_ref)
  VALUES (:message_id, :result_ref)
  ON CONFLICT(message_id) DO NOTHING;
  -- 若首次处理：执行业务写库或写事务 outbox
  -- 提交消费 checkpoint / 队列 ACK
COMMIT;
```

或使用队列原生事务：消费处理结果与 offset/ACK 在同一事务提交，外部系统通过
transactional outbox 保证不重复。对于无法加入事务的外部副作用，使用
`message_id + 业务唯一键` 的幂等接口，并保存首次结果供重试返回。

这样即使发生以下情况：

- 切换时 ACK 响应丢失；
- 旧代理转发 ACK 失败；
- 租约在网络抖动后超时；
- 消费者在处理完成后、ACK 前重启；

队列可能再次投递同一 `message_id`，但消费幂等表会返回首次结果，业务副作用只执行一次。
验收统计必须同时记录 `delivery_attempts` 和 `side_effects`；前者允许大于 1，后者必须
等于记录数。

## 12 分钟与 30 秒预算

容量控制器使用实测基线 `R0` 和分片最大积压份额 `f_max`，按下面的保守公式决定是否
启动下一批：

```text
T_available = 720 - W_p99_or_hard - L_tail
R0_required = (B * f_max * shard_count) /
              (migration_ratio * T_available)
```

均匀分片时 `f_max = 1/S`，公式退化为
`R0_required = B / (migration_ratio * T_available)`。

本次可执行模型的参数和结果为：

| 项目 | 值 |
| --- | --- |
| 总积压 | `1,000,000` |
| 分片数 / 每批分片 | `16 / 2`，共 8 批 |
| 参考基线速率 | `2,400 records/s` |
| 迁移限速比例 | `0.70`，即 `1,680 records/s` |
| 仿真时间步 | `0.01s` |
| 单记录处理流水线延迟 | `1.5s` |
| 封口到激活 | `0.8s` |
| 路由收敛 | `0.25s` |
| 实测最大切换窗口 | `1.05s`（硬门槛 30s） |
| 实测追平时间 | `597.53s`（硬门槛 720s） |
| 迁移的 active lease | `1,168`（每批 146） |
| 副作用 / 丢失 / 重投 / 租约过期 | `1,000,000 / 0 / 0 / 0` |
| 清单校验 | 8/8 批通过 |
| 按 30s 硬切换 + 2s 尾部估算的基线需求 | `2,076.4 records/s`，低于 `2,400` |

`597.53s` 是离散事件/时间步仿真结果，不是生产压测数字；它验证协议调度、计数不变量和
容量公式。生产上线前必须用真实队列和影子流量复测同一组门禁。

切换窗口的生产预算建议如下，所有阶段并行预热，不计入窗口：

| 阶段 | p99 目标 | 硬上限 |
| --- | --- | --- |
| 停止新租约、进入 SEALING | `100ms` | `2s` |
| 尾日志复制和清单导出 | `300ms` | `8s` |
| checksum/连续性校验与状态采纳 | `100ms` | `2s` |
| epoch 共识和路由版本发布 | `500ms` | `10s` |
| 路由收敛与旧 owner ACK 转发就绪 | `200ms` | `8s` |
| 合计 | `约1.2s` | `30s` |

如果某批在 30s 内不能完成，控制器按状态机处置：epoch 提交前中止并解除封口；
epoch 提交后继续前向恢复，同时保留旧 owner 转发，不允许把旧 epoch 重新设为可写。

## 分批灰度与门禁

批次不应按随机流量百分比切，而应按分片/队列所有权切，保证同一 `message_id`、
同一消费者组和同一租约状态始终落在一个迁移单元内。

推荐节奏：

1. 基线采集至少 24h：各分片 QPS、积压分布、p99、租约 TTL、ACK 延迟、重复率、
   复制 lag、CPU/网络余量。
2. 预发演练：单分片完整执行交接、迟到 ACK、旧代理重启、路由丢失和回切，至少 20 轮。
3. 内部队列单分片灰度，观察至少一个完整业务高峰。
4. 按 `1 -> 2 -> 4 -> 8 -> 16` 个分片扩大；本仓库仿真等价于 8 个 `2` 分片批次。
5. 每批之间检查所有门禁；任一门禁连续两个采样窗口失败，暂停后续批次。
6. 全部分片由新 owner 接管后，保留旧代理只读/转发角色至少 30 分钟或覆盖最大租约
   TTL；对账零漂移后才允许销毁旧代理状态。

进入下一批的硬门禁：

- `side_effects == 已处理记录数`，重复业务副作用为 0；
- 丢失记录为 0，清单 checksum 和日志摘要全部一致；
- 积压 ETA `<= 720s`，实测追平时间留至少 30s 余量；
- 单批切换 p99 `<= 2s`，p100 `<= 30s`；
- 迁移期可持续消费速率不低于规划基线的 70%；
- 未确认租约迁移数与封口时 active lease 数一致；
- epoch 栅栏拒绝事件中没有旧 owner 写成功；
- 生产者/消费者进程在线率 100%，仅允许可重试的短暂 `OWNER_HANDOFF`。

自动回滚复用同一交接协议，方向相反：封存新 owner 的增量状态，把切换后新产生的
ACK/日志反向复制给旧 owner，校验后推进新 epoch 并由旧 owner 激活。回滚同样迁移
当时的未确认记录和幂等索引；禁止在反向复制完成前清理任一侧 WAL。

## 故障与边界场景

| 故障 | 协议行为 | 正确性结果 |
| --- | --- | --- |
| 新 owner 预热时宕机 | 批次不进入封口，协调者重试或换候选 | 旧 owner 继续服务 |
| 封口后清单生成前旧代理故障 | 从持久化 WAL/共享日志和已复制位点恢复；计划内迁移要求尾日志可重建 | 已持久化记录不丢；未完成批次按恢复点重试 |
| Manifest checksum 不匹配 | 拒绝采纳，批次失败并保留旧状态 | 不发生半迁移 |
| 路由推送丢失 | 客户端 TTL 重拉；旧路由返回 fence/redirect | 最多一次可重试错误 |
| 消费者把 ACK 发到旧代理 | 旧代理校验 token 后转发新 owner | ACK 不丢、游标不回退 |
| ACK 响应丢失 | 消费者重试 ACK；队列返回 DUPLICATE 或租约超时重投 | 消费幂等保证副作用一次 |
| 租约在切换窗口过期 | 新 owner 将同一 seq 以 `attempt+1` 重入 requeue | 可能重复投递，不重复生效 |
| Producer 切换时重试 | 携带同一 `message_id`，`producer_dedup` 返回原 seq | 不重复入队 |
| 控制面/协调者故障 | 备用协调者从共识存储恢复 revision/epoch，转移操作幂等 | 不会重复推进 epoch |
| 网络分区导致旧 owner 与多数派隔离 | 旧 epoch 被栅栏；多数派可推进新 owner | 防止双主和分叉日志 |
| 新旧摘要不一致 | 暂停放量并触发回滚/对账 | 不允许进入下一批 |

需要特别区分计划内交接和非计划灾难：本设计对**计划内、旧代理存活到封口完成**的迁移
承诺 RPO=0 和有效处理一次。若旧代理所在机器瞬间损坏且队列 WAL 仅本地、未同步复制，
最后一批未复制的已确认写入无法由所有权协议数学保证；此时必须依赖副本复制、共享日志
或更严格的同步提交。上线前应明确队列存储的 durability 级别，不能把进程间交接协议
当作存储复制协议。

## 可观测性与审计

至少暴露以下指标，并按 `queue, shard, batch_id, old_owner, new_owner, epoch` 打标签：

- `queue_handoff_window_seconds{phase}`：封口、清单、激活、路由收敛耗时；
- `queue_handoff_batch_total{result}`：成功、中止、回滚、超时；
- `queue_handoff_leases_migrated`：每批迁移的 active lease 数；
- `queue_handoff_manifest_checksum_failures_total`：必须为 0；
- `queue_epoch_fenced_writes_total`：旧 epoch 被拒绝的写入数；
- `queue_late_ack_forwarded_total{result}`：旧代理转发的迟到 ACK；
- `queue_lease_expired_redelivery_total`：租约过期重投数；
- `queue_record_side_effect_total` 与 `queue_delivery_attempt_total`；
- `queue_backlog_age_seconds`、`queue_drain_eta_seconds`；
- `queue_consume_rate_records_per_second` 和相对基线的 `rate_ratio`；
- `queue_ack_cursor_regression_total`、`queue_log_digest_mismatch_total`。

每次状态转移写不可变审计事件：批次 ID、分片、旧/新 owner、epoch、时间戳、清单摘要、
租约数、高水位、阶段耗时、操作者和触发原因。验收报告由 `tools/handoff_gate.py`
生成到 `artifacts/handoff-report.json`，包含逐批窗口、迁移租约和全部布尔门禁。

## 本仓库的可执行验证

代码使用 Python 标准库，不依赖第三方测试框架：

```bash
python3 -m unittest discover -s tests -v
python3 tools/handoff_gate.py
```

已验证结果：

```text
Ran 9 tests in 6.49s
OK

Queue ownership handoff gate
  records                     : 1,000,000
  side effects                : 1,000,000
  drain time                  : 597.53s (budget 720s)
  max switch window           : 1.05s (budget 30s)
  migration rate              : 1680 rec/s (70% of 2400)
  unacked leases migrated     : 1,168
  duplicate process calls     : 0
  lost records                : 0
  worst-case baseline needed  : 2076.4 rec/s
  RESULT: PASS
```

测试覆盖：

- 百万记录默认场景的全部门禁；
- 容量公式和 70% 速率预算；
- 批次分片覆盖；
- active lease、token、checksum 和 epoch 栅栏；
- 旧 owner 迟到 ACK 转发与乱序确认游标推进；
- 重复 ACK、旧 token、租约过期重投；
- Producer 幂等键和封口后拒绝写入；
- 消费幂等账本把重复投递收敛为一次副作用。

文件职责：

- `src/queue_handoff/planner.py`：批次规划、容量公式和门禁判定；
- `src/queue_handoff/protocol.py`：`ShardState`、manifest、epoch fence 和协调器；
- `src/queue_handoff/ledger.py`：消费端幂等账本；
- `src/queue_handoff/simulation.py`：百万记录确定性时间步仿真；
- `tests/test_handoff.py`：协议与 SLO 单元/规模测试；
- `tools/handoff_gate.py`：运行规模仿真并写 JSON 验收报告。

## 生产实施顺序

1. 固化逻辑队列/分片身份、稳定端点、`message_id` 和 producer 幂等规则。
2. 让队列日志支持持久化序列号、ACK 游标、租约状态和跨 owner 复制。
3. 实现控制面批次状态机、epoch 共识、路由版本和旧 owner ACK 转发。
4. 接入消费幂等表或事务 outbox，并补齐重复投递监控。
5. 在预发用生产影子流量和故障注入演练 20 轮以上，验证 30s/720s 门禁。
6. 按分片批次灰度，每批自动对账和 ETA 门禁；全量后保留回切材料一个观察周期。
7. 确认旧代理无连接、无迟到 ACK、无管理面流量后，再销毁旧进程和本地状态。

上线 checklist 的关键条件是：容量公式用真实基线复算、故障矩阵全部通过、
`artifacts/handoff-report.json` 对应环境的门禁为 PASS，并且回滚协议已在演练中
证明可以迁移当时未确认记录。
