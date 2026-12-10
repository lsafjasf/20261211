# 幂等键存储跨集群迁移设计

## 1. 结论

采用“**稳定请求指纹 + 持久化状态机 + 稳定下游效果令牌 + 分片波浪迁移 + 路由纪元原子切换**”。
迁移不是把 1 亿个键一次性双存后再切流量，而是按指纹哈希分片，逐片完成
`复制 → CDC 追平 → 校验 → 分片切换 → 旧片回收`；控制面最后发布一个新的路由纪元，
全局切换时序预算 `4.73s`，仿真中 1 亿键迁移耗时 `24.85min`，严格总存储峰值额外 `18.27%`，
20,000 次延迟采样最大新增 `29.07ms`，125 个故障/竞态场景中重复物理副作用为 `0`。

这些数字由仓库内标准库参考模型和门禁复现：

```bash
PYTHONPATH=. python3 -m unittest discover -s tests -v
python3 -m idempotency_migration.gate --output artifacts/gate-report.json
```

## 2. 约束与验收口径

| 编号 | 要求 | 设计口径 | 参考模型结果 |
| --- | --- | --- | --- |
| R1 | 重复副作用为零 | 同一指纹只生成一个稳定 `effect_token`；记录 CAS 状态机与下游幂等令牌双重去重 | 125 个场景、31 次租约接管/下游去重命中，重复物理效果 `0` |
| R2 | 1 亿键 30 分钟迁完 | 1,000 个哈希分片，聚合有效复制速率按 `67,000 keys/s` 保守建模 | `1,491s = 24.85min` |
| R3 | 切换不超过 5 秒 | 预检、CDC barrier、路由 CAS、配置传播、确认/fence 串行预算 | `4,730ms` |
| R4 | 请求可多等 30ms | 本地路由+指纹+一次存储 CAS/读；并发在途最多 bounded wait `25ms`，硬上限 `30ms` | p99 `16.56ms`，max `29.07ms` |
| R5 | 额外存储 ≤20% | 按迁移期 A+B 总在线字节/基线严格计算；分片波浪和旧片即时回收 | 峰值额外 `18.27%` |
| R6 | 已成功请求不能重新执行 | `SUCCEEDED` 为不可变终态，重放直接返回快照，不进入副作用路径 | 所有成功后重试均 `REPLAY_SUCCEEDED` |

## 3. 关键设计判断

仅靠 `SET NX` 或“键迁移完成”不能保证零重复副作用。进程可能在“外部副作用已成功、
成功记录尚未落盘”之间崩溃；切换瞬间也可能存在旧集群上的在途 worker。因此必须同时满足：

1. **身份不变**：指纹规范化算法、命名空间、分片函数和效果令牌在迁移前后完全不变。
2. **状态可恢复**：每条幂等记录有版本、状态、owner、fencing token、租约和响应快照。
3. **执行可去重**：所有副作用系统接收由指纹派生的稳定幂等令牌；重试、租约接管和迁移
   重放都不得使用 attempt/worker 随机令牌。
4. **切换有唯一权威**：路由配置带单调 `epoch/version`，数据面请求绑定本地不可变路由快照；
   切换后旧 epoch 的写只能作为 straggler 经 CDC 收敛，不能重新成为权威。
5. **存储预算按峰值总账**：不能只算新集群元数据；迁移期旧片、新片、在途双份和已释放新片
   都要计入。分片波浪回收使双份只存在于少量在途分片。

如果某些下游不支持幂等令牌，也不能放松 R1：应把业务状态与幂等记录放入同一事务，或使用
事务性 outbox + 稳定事件键；否则只能保证“幂等存储不重复执行 handler”，不能严格保证
外部物理副作用为零。

## 4. 总体架构

```mermaid
flowchart LR
  CLIENT[客户端/上游服务] --> GW[API 与幂等中间件]
  GW --> FP[规范指纹计算]
  FP --> ROUTER[版本化路由表<br/>tenant/scope/fp-shard -> A|B|wave]
  ROUTER --> STORE_A[(旧集群 A<br/>迁移中分片)]
  ROUTER --> STORE_B[(新集群 B<br/>已接管分片)]
  STORE_A -.快照/扫描.-> COPY[并行回填 Worker]
  STORE_A -.CDC/binlog/oplog.-> SYNC[增量复制与校验]
  COPY --> STORE_B
  SYNC --> STORE_B
  GW --> EFFECT[下游业务/支付/订单<br/>稳定 Idempotency-Token]
  COORD[迁移协调器] --> ROUTER
  COORD --> GATE[SLO/存储/校验门禁]
  CHECK[Checksum 与回放对账] --> STORE_A
  CHECK --> STORE_B
```

核心组件：

- `IdempotencyMiddleware`：计算指纹、领取记录、等待/重放、执行副作用、提交响应快照。
- `FingerprintCanonicalizer`：固定规范化规则和 `fingerprint_version=1`。
- `VersionedRouter`：本地缓存路由快照，支持分片级 `A/B` 所有权和全局 `migration_epoch`。
- `MigrationCoordinator`：调度分片状态机、吞吐/存储准入、校验和 cutover 门禁。
- `BulkBackfill`：游标扫描、批次流水线、断点续传、幂等 upsert。
- `CdcReplicator`：捕获迁移期间 A 的增量，保留版本和时间戳。
- `Reconciler`：逐分片 checksum、热点键抽样、真实请求双读回放。
- `EffectDeduper`：把稳定 `effect_token` 传给所有副作用边界；不支持时改用事务 outbox。

## 5. 同一请求指纹

指纹不是客户端 `Idempotency-Key` 的简单哈希，而是请求语义身份：

```text
fingerprint = "fp_" + SHA-256(canonical_json({
  fingerprint_version: 1,
  tenant_id, scope, api_version,
  method, normalized_path, sorted_query,
  semantic_headers, idempotency_key,
  body_sha256
}))

effect_token = "eff_" + fingerprint
shard_id     = uint64(SHA-256(fingerprint)[0:8]) % shard_count
```

规则要点：

- JSON 使用键排序、无空白、UTF-8；路径消除重复 `/` 和尾部 `/`；query 按 key 排序。
- 只纳入影响业务语义的 header（如 `Content-Type`、租户/路由相关 header），不纳入易变 trace。
- 请求体直接算 SHA-256，避免大 body 全量规范化；但同一字节流必须得到同一哈希。
- 同一 `idempotency_key` 对应不同指纹时返回 `409 IDEMPOTENCY_KEY_REQUEST_MISMATCH`，
  不执行新副作用。
- 迁移期间不升级哈希算法；若未来升级，记录同时保存 `fp_v1/fp_v2`，切换期双索引但不计入
  本方案的 20% 预算内的长期结构。

## 6. 记录模型与状态机

```text
IdempotencyRecord {
  fingerprint, effect_token,
  state: CLAIMED | RETRYABLE | SUCCEEDED | REJECTED,
  version, fencing_token, owner, attempts,
  created_at, updated_at, lease_until, expires_at,
  migration_epoch,
  response_status, response_headers, response_body_ref/inline_body,
  error_code, checksum
}
```

状态转换：

```mermaid
stateDiagram-v2
  [*] --> CLAIMED: 原子 CAS 创建
  CLAIMED --> SUCCEEDED: 副作用成功且响应持久化
  CLAIMED --> REJECTED: 确定性业务拒绝并缓存响应
  CLAIMED --> RETRYABLE: 瞬时错误/超时，租约保留
  RETRYABLE --> CLAIMED: 同 token 重试或租约接管
  CLAIMED --> CLAIMED: 租约过期后 CAS 接管, fencing+1
  SUCCEEDED --> [*]: 后续请求直接重放
  REJECTED --> [*]: 后续请求直接返回缓存拒绝
```

写入顺序必须是：**先 durable claim → 执行带稳定令牌的副作用 → 再 CAS 提交终态响应 → 返回客户端**。
`SUCCEEDED` 一旦提交不可变；响应体较大时可压缩内联或写入已有对象存储，记录只保存引用和摘要，
但重放路径必须能在 30ms 预算内取得响应。

## 7. 请求路径与零重复语义

### 7.1 正常请求

1. 中间件在本地完成规范化和指纹计算，路由表从本地不可变快照解析到当前分片集群。
2. 对 `idempotency:<scope>:<fingerprint>` 执行条件创建：
   - 不存在：CAS 创建 `CLAIMED(version=1)`，拿到租约和 `fencing_token=1`。
   - 已是 `SUCCEEDED/REJECTED`：读取响应快照并返回，不调用业务 handler。
   - 存在有效 `CLAIMED` 且 owner 不同：订阅完成通知或短轮询，最多等待剩余 30ms 预算。
   - 租约过期或 `RETRYABLE`：用 `expected_version` CAS 接管，`version/fencing_token/attempts` 递增。
3. 调用业务副作用时固定传递：
   `Idempotency-Key: idem-<fingerprint>`（或下游等价幂等字段）。该值来自指纹，不随尝试变化。
4. 下游成功后，将 HTTP 状态、响应头、响应体或对象引用一次性 CAS 到 `SUCCEEDED`。
5. 只有终态提交成功后才向客户端返回成功；客户端重试同一指纹时命中终态。

### 7.2 在途并发

同一指纹的第二个请求不会创建第二个 claim，也不会执行副作用：

- 优先通过集群订阅/变更通知等待 owner 提交终态；通知丢失时以 1–2ms 间隔短轮询。
- 等待 deadline 为请求剩余预算与 `25ms` 的较小值，给路由/序列化/网络保留约 5ms。
- 等待期间收到 `SUCCEEDED` 即返回缓存响应；超时返回 `409 IDEMPOTENCY_IN_PROGRESS`
  或 `425 Too Early`，带 `Retry-After`，客户端用同一指纹重试。该响应不代表副作用失败。
- 不采用“两个集群各写一次、谁先成功谁执行”的模式；每个分片在任一路由版本中只有一个权威存储。

### 7.3 崩溃、超时和切换竞态

| 故障点 | 恢复行为 | 重复副作用控制 |
| --- | --- | --- |
| claim 写入后 worker 崩溃 | 租约到期后新 owner CAS 接管 | 使用同一 `effect_token`；下游去重或返回原结果 |
| 下游已成功但完成记录未写 | 接管者重试同一稳定令牌 | 下游幂等表/唯一约束保证一个物理效果 |
| 下游超时、结果未知 | 先按 token 查询下游结果；无法确认则重试 | 禁止生成新 token；必要时走对账 |
| cutover 时旧 worker 仍在执行 | 旧集群完成更新，CDC 把终态复制到 B | 客户端新路由读 B 终态；旧完成只做复制 |
| 路由配置延迟收敛 | 请求绑定本地快照；旧 epoch 请求仍写 A | CDC 继续运行至 lag=0，并保留宽限/ fence 窗口 |
| B 校验失败 | 分片不进入 cutover，继续以 A 为权威 | 失败分片可重放修复，不影响其他分片 |

参考模型的 `correctness.py` 精确模拟了上述五类路径和 120 个随机交错请求；门禁结果为
`physical_effects=125`、`duplicate_physical_effects=0`、`downstream_dedup_hits=31`。

### 7.4 30ms 额外延迟预算

迁移不要求每个请求都双读或跨集群 fanout；稳态只访问路由解析出的一个集群。

| 新增环节 | p99 预算 | 说明 |
| --- | --- | --- |
| 本地路由快照查表 | ≤0.1ms | 无网络 |
| 规范化 + SHA-256 | ≤0.5ms | body 只算哈希；大 body 可流式 |
| 指纹记录读/claim 前置读 | ≤2ms | 同机房 KV p99 |
| claim CAS 持久化 | ≤3ms | 批处理/流水线不用于请求路径 |
| 响应解码/小 body 复制 | ≤0.5ms | 大响应走对象存储引用 |
| 并发在途 bounded wait | ≤25ms | 典型 p99 约 12ms，硬上限 25ms |
| 网络与调度余量 | ≥1ms | 总计最坏约 29–30ms |

`latency.py` 用 20,000 个三类请求样本（终态重放 62%、新 claim 28%、并发等待 10%）建模，
结果 p50 `2.951ms`、p99 `16.559ms`、p999 `25.428ms`、max `29.066ms`。
上线前必须用生产 histogram 替换这些假设；若 p99 接近 27ms，应把并发等待上限降到 20ms，
让并发请求快速收到 `409/425` 并由客户端退避重试，而不是突破 30ms。

## 8. 1 亿键、30 分钟迁移流水线

### 8.1 分片与吞吐

默认把指纹空间分为 `1,000` 片，每片约 `100,000` 键。该粒度便于并行、校验和按片回收。
容量下限：

```text
最低平均速率 = 100,000,000 / 1,800s = 55,556 keys/s
保守目标速率 = 70,000 keys/s，计入 3% 重试/抖动后有效 67,900 keys/s
纯复制时间 ≈ 100,000,000 / 67,900 = 1,473s
```

参考仿真包含快照调度、批次重试、CDC sync、checksum、分片切换和旧片 drain，总耗时
`1,491s（24.85min）`，相对 30 分钟有 `309s` 余量。生产参数建议：

- 每批 `512–2,000` 键，使用 pipeline/batch 写入；避免单键 `SET`。
- `32–64` 个回填 worker，每分片一个游标，worker 内多条流水线连接。
- 全局令牌桶初始 `70k–90k keys/s`，并设置集群 CPU、网络、在线 p99 水位联动降速。
- 断点以 `(shard_id, cursor/last_key, snapshot_version, batch_id)` 持久化；重跑使用幂等 upsert。
- 禁止 `KEYS`；使用 `SCAN`/分片 range scan 或存储原生快照导出。

### 8.2 快照、增量和 TTL

1. 从 A 获取一致性快照点 `S0`（快照版本或 binlog/oplog 位点）。
2. 并行导出 `S0` 时刻全部键，保留原始 `expires_at` 绝对时间，不把剩余 TTL 重置为新值。
3. 对 `S0` 之后的变更启动 CDC，按相同分片和版本顺序写入 B。
4. 对迁移窗口内 TTL 可能到期的键优先搬迁；若原 TTL 短于“迁移完成 + 重试保留期”，
   在迁移控制面批准后把 `expires_at` 下限抬到 cutover 后至少一个完整去重窗口。
   该 TTL 延长计入存储预算并单独监控。
5. 批量写入必须保留 `version/fencing_token/state/response`，不能把记录压缩成仅 key-value。

### 8.3 校验门禁

每个分片只有全部校验通过才能进入切换：

- 键数一致、TTL 一致、记录版本单调无回退。
- 按指纹排序的 `count + xxhash64/sha256(canonical(record))` checksum 一致。
- 热点键（访问 Top N 或最近 24h 成功请求）100% 逐字段比对。
- 普通键按至少 1% 且每分片不少于 10,000 条抽样；不一致则全量修复。
- 从生产访问日志采样真实请求，分别在 A/B 协议层执行 `claim/replay`，比较返回状态和响应体。
- 任意不一致写入差异表，分片回到 `SYNCING/REPAIR`，禁止带差异 cutover。

## 9. ≤20% 额外存储的实现方式

“额外存储”按最严格口径解释：迁移期间任意时刻，A 与 B 上所有相关分片的在线字节总和，
减去迁移前 A 基线字节，不得超过基线的 20%。不能用“B 是新集群、A 最后会下线”忽略峰值双份。

### 9.1 分片波浪与旧片回收

每个分片的状态机为：

```text
PENDING -> COPYING -> SYNCING -> VERIFYING -> CUTOVER -> DRAINING -> RELEASED
```

- `COPYING`：A 原片仍服务权威流量，B 并行接收批量副本。
- `SYNCING`：CDC 追平复制期间增量。
- `VERIFYING`：checksum、抽样和回放对账。
- `CUTOVER`：路由表中该分片原子改为 B，参考模型按 `0.25s` 建模。
- `DRAINING`：保持 A 等待旧 epoch 在途完成和 CDC 尾部，默认 `6s`。
- `RELEASED`：幂等删除 A 分片并回收空间；删除用异步 `UNLINK`/批量范围删除，可重试。

准入器按“已准入分片的最坏提交占用”控制：

```text
已提交最坏占用 =
  未释放 A 分片的完整基线字节
  + 已准入但未释放分片在 B 的完整新记录字节
  + 已释放分片在 B 的完整新记录字节

仅当 已提交最坏占用 - baseline <= 20% * baseline 时，才允许新分片进入 COPYING。
```

参考配置假设每键基线 `1,200B`，新紧凑记录增加 `154B/key`（元数据、版本/租约、
二级索引/checksum），长期新集群逻辑开销约 `12.83%`。仿真峰值额外比例为 `18.27%`，
峰值同时在途双份分片 `177`，未突破 `20%`。

### 9.2 降低存储开销的手段

- 固定字段使用紧凑二进制编码或 Protobuf，不存冗长 JSON；响应头只存白名单。
- 响应体压缩（zstd/lz4）；大于阈值的响应写入已有对象存储，记录保存 `bucket/key/sha256/size`。
- 指纹和效果令牌使用固定长度摘要，避免同时保存多个可推导字段。
- TTL 索引与主键索引合并，避免额外二级索引；持续监控索引放大。
- checkpoint/差异表使用独立小存储并设置保留期，同时纳入总预算看板。
- A/B 使用相同副本数和可比压缩配置；B 的压缩收益作为安全裕量，不在容量模型中提前花掉。

若组织口径允许“B 目标容量替代 A 基线、最终替换副本不算额外”，可采用全量预拷贝加一次全局
切换，吞吐仍满足 30 分钟；但迁移峰值会接近 `2x`，不符合本任务的严格 `≤20%` 解释，
因此默认采用分片波浪。

## 10. ≤5 秒全局切换

分片级切换在 30 分钟迁移中持续完成；最终全局 cutover 是路由纪元和迁移完成屏障，
而不是搬运数据。门禁使用保守串行时序：

| 阶段 | 预算 | 门禁条件 |
| --- | --- | --- |
| Preflight 总检 | 650ms | 全部分片校验通过、checksum 0 mismatch、存储水位低于 19%、无未处理差异 |
| CDC barrier | 450ms | A→B 各分片 lag=0，位点推进到屏障 `E_cut`，重试队列清空 |
| 原子路由纪元提交 | 30ms | 事务 KV/etcd 提交 `epoch+1` 和全局默认 B；CAS 失败即中止 |
| 配置传播最坏值 | 3,100ms | 数据面 watch/长轮询收敛；p99 假设 1,800ms，deadline 3s |
| 流量确认与 fence | 500ms | 路由器上报新 epoch；旧 epoch 写进入 fence/CDC 旁路 |
| **合计** | **4,730ms** | `≤5,000ms` |

切换协议：

1. 协调器创建不可变 `cutover_epoch` 和屏障位点，暂停非必要修复。
2. 等待 CDC 到达屏障，再做一次分片 checksum 快验和关键请求回放。
3. 一次事务发布路由表：`default_authority=B`、`epoch=E+1`、各分片最终 owner。
4. 数据面本地快照更新后，新请求只访问 B；请求生命周期内不切换路由，避免一个请求跨集群。
5. 仍持有旧快照的实例可能写 A；该写入携带 epoch，CDC 继续复制到 B，并设置短 fence/grace。
6. 切换成功后保留 A 只读和 CDC 至少一个去重 TTL/观察窗口；A 未回收前可一键回滚。

5 秒预算只覆盖控制面切换和传播，不包含 30 分钟数据搬迁；重活必须在切换前完成。

## 11. 回滚与故障处理

| 阶段 | 异常 | 动作 | 影响 |
| --- | --- | --- | --- |
| 回填中 | worker/批次失败 | 游标断点重试，批次幂等 | 不影响 A 流量 |
| 校验中 | checksum 不一致 | 阻塞该片切换，按差异键修复并重验 | 其他片继续 |
| 分片切换后 | B 延迟/错误率越线 | 路由表单片回指 A；CDC 保证增量不丢 | 秒级配置翻转 |
| 全局切换后 | B 严重故障且 A 仍保留 | 发布新 epoch 回滚默认权威到 A，B 转修复副本 | 路由翻转 ≤5s |
| A 已释放 | B 数据问题 | 从快照/CDC/对象存储重建受影响分片，按稳定 token 对账 | 禁止无校验重建 |
| 存储越线 | 峰值预测超 20% | 准入器暂停新分片，优先完成最小在途片并回收 A | 迁移降速，在线不受影响 |
| 传播超时 | 3s 内路由未收敛 | 不宣告 cutover 成功，保持双轨并修复推送 | 切换失败但无正确性损失 |

回滚安全依赖：旧片在观察窗口内未删除、CDC 仍运行、记录版本和稳定令牌未变。
生产可把仿真中的 `DRAINING -> RELEASED` 拆成 `DRAINING -> RELEASING -> DELETED`，
物理删除延迟到全局观察期结束后；这会增加少量旧片存储，但准入器会把它计入 20% 总账。

## 12. 生产映射与上线 Runbook

### 12.1 接口抽象

```python
class IdempotencyStore(Protocol):
    def get(self, fingerprint: str) -> IdempotencyRecord | None: ...
    def cas(self, expected_version: int, record: IdempotencyRecord) -> bool: ...
    def bulk_upsert(self, records: list[IdempotencyRecord]) -> None: ...
    def checksum(self, shard: int) -> str: ...
```

- Redis/Valkey：用 Hash/JSON 或紧凑二进制存储记录；`WATCH/MULTI` 或 Lua 实现 CAS，
  `HSCAN` 分片扫描，pipeline 批量迁移；注意 Redis 单键大小和集群 slot 与本方案 shard 对齐。
- CockroachDB/PostgreSQL：以 `fingerprint` 为主键，`UPDATE ... WHERE version=$old` 实现 CAS，
  批量 `COPY`/`INSERT ... ON CONFLICT DO UPDATE`；CDC 用 changefeed/logical replication。
- ScyllaDB/Cassandra：按 `fingerprint` 分区，使用轻量事务或 `IF version`；批量写入和
  repair/checksum 替代全表扫描。
- 路由配置放在 etcd/Consul/事务数据库，客户端 watch + 本地快照；配置发布本身用一次 CAS。

### 12.2 上线步骤

1. 冻结指纹契约和 `fingerprint_version=1`；发布支持双集群路由的中间件，但路由仍全指 A。
2. 压测指纹计算、claim CAS、重放和 bounded wait；用生产 p99 替换本文延迟假设。
3. 在影子环境用 1 亿条合成记录跑完整迁移，验证吞吐、存储峰值、checksum 和故障注入。
4. 生产先迁 1% 分片（约 10 片），观察至少一个业务峰值和 TTL 周期。
5. 按存储预算和速率门禁扩大到 10%、50%、100%；每个阶段保留回滚能力。
6. 全部分片 ready 后执行全局 cutover 演练（先在预发计时），正式切换只发布路由纪元。
7. 切换后观察 `old_epoch_writes`、A 读计数、CDC lag、重复效果告警和响应重放率。
8. 观察期结束且对账为零后，才允许删除 A 分片和下线集群。

### 12.3 必看指标与告警

- `idempotency_replay_total{state=SUCCEEDED}`、`idempotency_claim_total{action}`。
- `idempotency_cas_conflict_total`、`idempotency_lease_takeover_total`。
- `downstream_effect_dedup_hits_total`、`physical_effect_duplicate_total`（必须恒为 0）。
- `migration_keys_copied_total`、`migration_throughput_keys_per_second`、`migration_eta_seconds`。
- `migration_storage_extra_ratio`、`migration_dual_shards`、`cdc_lag_seconds`。
- `cutover_propagation_seconds`、`route_epoch_current`、`old_epoch_write_total`。
- `idempotency_added_latency_ms{p99,p999}`、`idempotency_in_flight_wait_timeout_total`。
- `checksum_mismatch_total`、`reconcile_diff_keys_total`。

红线：任何 `physical_effect_duplicate_total > 0`、成功记录返回非重放却再次调用副作用、
迁移 ETA 超过 30 分钟、存储峰值超过 20%、cutover 超过 5 秒或新增延迟 p99 超过 30ms，
都应自动暂停推进并触发人工处置。

## 13. 参考实现与验证结果

仓库提供无第三方依赖的可执行参考模型：

- `idempotency_migration/model.py`：规范化指纹、稳定 effect token、记录状态机。
- `idempotency_migration/store.py`：集群 KV 抽象、版本 CAS、checksum、容量统计。
- `idempotency_migration/effects.py`：下游稳定幂等令牌与物理效果台账。
- `idempotency_migration/protocol.py`：claim、租约接管、成功提交、崩溃恢复和请求处理。
- `idempotency_migration/migration.py`：1,000 分片波浪迁移虚拟时钟仿真和存储准入。
- `idempotency_migration/cutover.py`：5 秒切换时序预算。
- `idempotency_migration/latency.py`：30ms 新增延迟采样模型。
- `idempotency_migration/correctness.py`：125 个成功重放、崩溃、竞态、并发和重试场景。
- `tests/test_idempotency_migration.py`：9 个单元/门禁测试。
- `artifacts/gate-report.json`：最近一次完整门禁输出。

验证命令：

```bash
PYTHONPATH=. python3 -m unittest discover -s tests -v
python3 -m idempotency_migration.gate --output artifacts/gate-report.json
```

最近一次结果：9 个测试全部通过；门禁 `passed=true`。迁移 `1491s/24.85min`，
平均 `67,069 keys/s`；峰值额外存储 `18.27%`；cutover `4,730ms`；延迟 p99 `16.559ms`、
max `29.066ms`；正确性场景 `125` 个请求对应 `125` 个物理效果，重复物理效果 `0`。

## 14. 适用边界

本方案给出的是可落地协议和容量模型，不是对具体生产集群的性能承诺。真实 RTT、批次吞吐、
平均记录大小、副本因子、CDC 延迟和下游幂等能力必须通过影子压测校准。尤其当业务副作用
无法携带稳定幂等键、也无法加入同一事务/outbox 时，“重复副作用为零”在分布式崩溃下
无法仅靠迁移工具保证；应先改造副作用边界，再执行迁移。
