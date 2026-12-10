# 双版本载荷契约协商设计与验证

## 1. 需求与验收映射

| 硬约束 | 设计机制 | 自动证据 |
| --- | --- | --- |
| 上下游同时升级时支持双版本协商 | 端点声明 `{2,1}` 或 `{1}`，Hello/Accept 选择最高公共版本 | `negotiation-rules`、36 个并发会话 |
| 并发持续交替发送 | 多路由线程池，包含双新、旧消费端、旧生产端和奇偶交替会话 | `concurrent-workload` |
| 字段缺失为零 | 每版本独立 schema，必填字段缺失即拒绝并计数 | `missing_field_violations = 0` |
| 类型下降为零 | 严格 JSON 类型校验，不做字符串转数字、浮点截断、bool 当 int | 7 类降级负向用例全部拒绝 |
| 未知扩展丢弃为零 | 非本版本已知键全部进入 `extensions`，并做 canonical 字节级往返比对 | `unknown_extension_drops = 0`、5376 个扩展键保留 |
| 协商 20 秒内完成 | 每次握手记录 `perf_counter` 耗时，汇总最大值并与 20s 比较 | 默认实测最大约 19ms；20 轮重复压测最坏约 31ms |
| 旧消费端可多运行 10 分钟 | V1 编解码与旧能力保留，`CoexistenceWindow` 固定 600s 边界 | `legacy-coexistence` 边界探针通过 |
| 载荷体积最多增加 15% | V2 仅增加紧凑 `region` 字段，逐记录配对比较 V1/V2 业务载荷 | 最大业务载荷比率约 `1.081` |
| 每条记录只按一个协商版本解释 | 会话结果不可变，帧版本和 `session_id` 必须等于协商结果 | `version_pinning_violations = 0`、错版/错会话拒绝测试 |

## 2. 契约版本模型

参考实现使用两个明确版本：

- `V1 = 1`：包含 `record_id`、`event_type`、`sequence`、`amount_minor`、
  `currency`、`occurred_at`、可选 `tags`。
- `V2 = 2`：完整保留 V1 字段名和类型，仅新增必填 `region`。

类型规则是严格且单向的：整数就是 JSON integer；`12345.0`、`"12345"` 和
`true` 都不能替代 `amount_minor`。这避免升级过程中通过隐式 coercion 形成
“看起来能读、语义已下降”的记录。

未知扩展采用开放保留策略。例如 V1 会话收到携带 `region` 的帧时，V1 解码器
不会把它映射成 V2 的 `region` 字段，而是把它作为不透明扩展保存在
`record.extensions["region"]`。因此同一条记录不会同时套用 V1 和 V2 语义。

## 3. 协商与版本钉住

每个路由拥有独立的内存字节传输和一次性握手：

```text
Producer profile {2,1} -- Hello(session_id, offered_versions) --> Consumer
Consumer selects highest common version
Producer <-- Accept(session_id, version=2, responder_versions={2,1}) --

Session(version=2, session_id) is immutable
Record frame:
{
  "protocol": "dual-version-payload-contract",
  "session_id": "...",
  "contract_version": 2,
  "sequence": 0,
  "record": { ... V2 fields and preserved extensions ... }
}
```

协商规则是纯函数：按发起方偏好顺序寻找第一个响应方支持的版本。双方都支持
V2 时选择 V2；任一端只有 V1 时选择 V1；没有公共版本时抛出
`NegotiationError`，绝不静默猜测。

握手完成后，`NegotiationEndpoint` 保存不可变 `NegotiationResult`。接收每条
记录时同时校验信封中的 `session_id`、`contract_version` 和会话协商值；任一
不一致都会抛出 `FrameError`。这使得“一个协商版本”不仅是文档约定，也是解码
入口的强制条件。

## 4. 并发交替负载

默认校验创建 36 个独立会话：

- 12 个长期路由：6 个双端 V2、2 个双版本生产者到旧 V1 消费者、
  2 个旧 V1 生产者到双版本消费者、2 个双旧端 V1。
- 24 个短交替会话：偶数轮双端协商 V2，奇数轮双版本生产者连接仅支持 V1
  的旧消费者。

每个路由启动生产者和消费者两个线程，所有路由再由线程池并发调度。默认共发送
1680 条记录；每条记录都携带确定性的未知扩展，包括 trace、租户、布尔交替
标记和每 5 条出现的批次号。消费者执行四类核对：

1. 严格 schema 解码，统计缺失字段和类型下降；
2. 校验帧版本、会话 ID 和记录版本；
3. 逐条比对未知扩展键值，并统计丢失数；
4. 将解码后的记录重新编码，与原始 canonical JSON 帧做字节级比较。

所有计数在 `artifacts/contract-negotiation-report.json` 中保留。若任一路由
线程异常、记录数不一致、出现违规或体积超预算，校验脚本以非零状态退出。

## 5. 10 分钟共存与体积预算

`CoexistenceWindow` 将旧版本共存窗口固定为 `600` 秒，并对边界做确定性审计：

- `cutover_at`：V1 可用；
- `deadline - 0.001`：V1 可用；
- `deadline`：按完整 10 分钟边界仍可用；
- `deadline + 0.001`：V1 不可用。

真实系统中，这对应新版本切换后至少保留旧消费者入口、旧 schema 解码器和在途
消息排空能力 10 分钟；不能在切换瞬间删除 V1 code path。

体积预算以不含传输信封的 canonical record 字节为准，同时保留完整帧比率作为
辅助指标。V2 只增加 `"region":"cn-east-1"`；默认负载 840 个 V2/V1 配对样本的
最大业务载荷比率为 `1.079245`，独立 20 序列基准的最大值为 `1.081081`，即
最大增长约 `8.11%`，距离 `15%` 上限仍有约 6.9 个百分点余量。计入统一信封后，
完整帧最大比率约 `1.056`，因为两端共享固定信封开销。若未来加入更大字段，应把
该配对基准纳入 CI 门禁。

## 6. 测试与证据

```bash
python3 -m unittest discover -s tests -v
python3 run_demo.py
python3 validate_slo.py
```

常用压测参数：

```bash
python3 validate_slo.py \
  --routes 24 --records 200 \
  --alternating-sessions 48 --alternating-records 24 \
  --output artifacts/contract-negotiation-report.json
```

当前交付包含：

- `contract_negotiation/protocol.py`：schema、严格类型、canonical JSON、帧解码；
- `contract_negotiation/session.py`：Hello/Accept 和版本钉住端点；
- `contract_negotiation/transport.py`：线程安全字节队列；
- `contract_negotiation/coexistence.py`：10 分钟共存边界策略；
- `contract_negotiation/workload.py`：并发交替负载和聚合指标；
- `contract_negotiation/validation.py`：SLO 检查与报告；
- `validate_slo.py`：命令行门禁；
- `tests/`：12 个单元、并发和 CLI 回归测试。

## 7. 生产映射与边界

参考实现使用进程内队列，目的是让契约正确性和 SLO 可重复验证；迁移到生产时，
可将 `ByteQueueTransport` 替换为 TCP/TLS、gRPC stream、Kafka 或消息队列封装，
但必须保留三个不变量：

1. 协商结果在会话/连接/消费组生命周期内不可变；
2. 每条消息显式携带协商后的契约版本，并由对应版本解析器处理；
3. 未知扩展透传或保存原始字节，不能在中间层按旧 schema 裁剪。

对于无连接消息队列，可在生产/消费组配置或消息信封中完成等价协商：生产者先
发布能力声明，消费者返回支持版本；一旦路由或分区绑定版本，后续消息沿用该
版本，重新协商必须建立新的会话代际并处理在途记录。

本参考的 20 秒协商上限在本机线程调度下有极大余量；生产网络应额外把握手超时、
重试和控制面传播时间纳入同一预算。10 分钟窗口目前通过确定性边界测试证明策略
正确；若需要真实长稳演练，可复用 `CoexistenceWindow` 和 `run_route` 思路编写
600 秒时钟驱动或真实等待的 soak 脚本。
