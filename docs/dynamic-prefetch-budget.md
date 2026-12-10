# 动态预取预算运行时设计

> 状态：可运行参考实现 ｜ 语言：Python 3.10+（仅标准库）
> 代码入口：`prefetch_runtime/controller.py`、`prefetch_runtime/engine.py`、`prefetch_runtime/benchmark.py`

## 1. 需求与验收口径

消息消费运行时根据上游延迟动态调整预取预算，也就是消费者侧允许的最大未确认消息数。
高延迟状态下，未确认量相对常规预算下降 70%，同时满足：

| 编号 | 指标 | 门槛 | 统计口径 |
| --- | --- | --- | --- |
| S1 | 高延迟窗口投递 p99 | ≤ 120 ms | 从消息完成拉取/派发进入运行时，到业务 Worker 开始处理的虚拟/真实耗时，1 ms 采样 |
| S2 | 进程 RSS 峰值 | ≤ 384 MiB | `/proc/<pid>/status` 的 `VmRSS` 或 `process_resident_memory_bytes`，全基准窗口峰值 |
| S3 | 消费吞吐保留率 | ≥ 90% | 自适应策略高延迟窗口完成速率 / 同负载静态预算基线 |
| S4 | 重复投递率 | < 0.01% | 重复投递尝试数 / 总投递尝试数；包含 ACK 丢失、租约重投 |
| S5 | 高延迟未确认收缩 | ≥ 70% | 高延迟稳定窗口实际未确认峰值/均值，以及控制器目标预算相对 `base_budget` 的降幅 |

参考基准使用可复现的虚拟时钟仿真，不依赖外部 Broker。命令与实测结果见第 8 节。

## 2. 问题分析

固定大预取窗口在低延迟时可以掩盖网络和调度抖动，但在上游延迟升高时会带来三个问题：

1. 更多消息已被拉到消费者本地，形成队列堆积；FIFO 排队尾部会把投递 p99 推过 120 ms。
2. 每条未确认消息都持有元数据、上下文和可能的 payload 引用；大窗口会抬高 RSS，并放大 GC/内存压力。
3. ACK 丢失或租约过期后，大窗口中的在途消息更容易被重复投递；若业务没有幂等边界，重复还会变成重复副作用。

因此，预取预算不能只按吞吐静态配置，而要把“上游延迟信号 → 预算上限 → 实际信用 → 队列/内存/重复率”组成闭环。

## 3. 总体架构

```text
上游 Broker / Upstream
        │  fetch latency samples
        ▼
LatencySampler ── EWMA + 滞回状态机 ──► PrefetchBudgetController
                                          │ target_budget T
                                          ▼
CreditGate: credits = max(0, T - unacked)
                                          │ batch fetch
                                          ▼
                       Prefetch Queue / In-flight / Worker Pool
                                          │ handler success
                                          ▼
                 AckManager + IdempotencyLedger + LeaseRenewer
```

核心组件：

- `PrefetchBudgetController`：纯函数式控制律，输入上游延迟，输出目标预算、比例和模式；可直接嵌入真实消费者。
- `CreditGate`：用 `target_budget - current_unacked` 计算剩余拉取信用，预算下降时停止新拉取，已有消息按 Worker 处理速度自然排空。
- `IdempotencyLedger`：以 `message_id + payload_sha256` 为幂等键，记录首次处理结果和投递次数；重复投递在业务逻辑前被识别。
- `MessageConsumptionSimulation`：虚拟时钟事件模型，包含 Broker 积压、传输延迟、Worker 池、ACK 丢失、重投、RSS 采样和分阶段指标。
- `Benchmark` 与 `prefetch_slo_gate.py`：生成报告并执行 SLO 门禁，可用于 CI、压测归档和上线卡点。

## 4. 动态预算控制律

参考基准配置（`SimConfig.base_budget=1000`，控制器见 `engine.py`）：

```python
BudgetConfig(
    base_budget=1000,
    min_budget=96,
    latency_low_ms=18.0,
    latency_high_ms=50.0,
    high_reduction_ratio=0.70,
    ewma_alpha=0.35,
    enter_samples=2,
    exit_samples=3,
)
```

延迟先做指数平滑：

```text
L_ewma[t] = α * L_sample[t] + (1 - α) * L_ewma[t-1]
```

预算比例在低延迟和高延迟阈值之间线性映射，高延迟地板为 `1 - 0.70 = 0.30`：

```text
r(L) = 1 - 0.70 * clamp((L - 18) / (50 - 18), 0, 1)
T_raw = round(base_budget * r(L))
T = clamp(T_raw, min_budget, min(base_budget, memory_cap))
```

当平滑延迟达到 50 ms 并连续 2 个控制周期确认时，控制器进入 `HIGH`；当延迟降到 18 ms 以下并连续 3 个周期确认后才回到 `NORMAL`。进入和退出阈值不同，避免延迟在边界附近抖动导致预算反复伸缩。

以 `base_budget=1000` 为例：

| 上游 EWMA 延迟 | 预算比例 | 目标未确认上限 | 相对常规预算 |
| --- | ---: | ---: | ---: |
| ≤ 18 ms | 100% | 1000 | 0% 下降 |
| 34 ms | 65% | 650 | 35% 下降 |
| ≥ 50 ms | 30% | 300 | 70% 下降 |

信用计算：

```text
credits = max(0, target_budget - unacked_count)
fetch_batch_size = min( configured_batch_size, credits )
```

这里的 `unacked_count` 应覆盖 Broker 已派发但未收到 ACK 的消息，包括网络在途、本地预取队列和 Worker 正在处理的消息；参考仿真中对应 `in_transit + ready_queue + active`。这样预算收缩不仅修改配置值，还会真实停止超额拉取。

内存保护是第二层钳制：

```text
bytes_per_slot = max(metadata_bytes, average_message_bytes + metadata_bytes)
memory_cap = floor(memory_budget_bytes / bytes_per_slot)
T = min(T_latency, memory_cap, base_budget)
```

参考配置预留 `320 MiB` 给消息槽位和运行时元数据，为 `384 MiB` RSS 硬顶保留约 64 MiB 给 Python/Go/JVM 运行时、页表、分配器碎片和监控客户端。

## 5. 投递延迟与吞吐保护

p99 的主要组成是上游拉取延迟、本地队列等待和 Worker 调度。控制律并不直接假设上游延迟等于业务处理延迟，而是把它作为队列堆积风险的先行信号：

- 高延迟时把窗口从 1000 降到 300，减少同时停留在本地队列中的消息数，从而压缩 FIFO 排队尾部。
- Worker 并发数保持不变；预算只限制预取深度，不限制已派发消息的处理并发。参考基准使用 32 个 Worker、单条处理时间约 0.8–4.2 ms。
- 受控到达率场景按 `2400 msg/s` 注入，低于高延迟预算在仿真模型中的管道承载能力，因此自适应策略不需要通过丢弃或拒绝消息来降低负载。
- 与同负载、固定 `1000` 预算的静态基线对比，高延迟窗口吞吐分别为 `2391.81` 和 `2392.25 msg/s`，保留率 `99.98%`，远优于“最多下降 10%”的允许边界。

若生产压测发现吞吐保留率低于 90%，应优先调大 `min_budget`、提高 Worker 并发或增大 fetch batch，而不是关闭延迟保护；控制器仍应保持高延迟降幅不低于 70% 的验收配置，或通过更准确的延迟阈值重标定。

## 6. 重复投递控制

消息系统通常提供 at-least-once 语义，以下情况都可能产生重复投递：

- 业务处理成功但 ACK 响应丢失；
- 处理时间超过租约，Broker 重新投递；
- 消费者进程在 ACK 前崩溃；
- 网络分区导致提交/ACK 状态模糊。

运行时采用三层防护：

1. **租约与续约**：每条派发消息带租约截止时间；活跃 Worker 周期性续约，租约时长应大于 p99 处理时间的数倍，避免正常慢处理被误重投。
2. **成功后 ACK 与优雅排空**：Handler 成功后立即 ACK；关闭时停止新拉取，等待在途 Handler 完成并 ACK，超时再按可重试错误退出。
3. **幂等账本**：运行时在调用业务 Handler 前查询 `message_id + content_hash`。首次投递执行并记录结果；已完成的重复投递直接 ACK，不重复执行业务副作用。账本采用 TTL + 最大条目数和插入顺序惰性淘汰，避免无界内存增长。

参考仿真注入 `0.00001–0.00002` 的 ACK 丢失概率。200,000 条饱和压测中出现 2 次重投，重复投递率约 `0.0010%`，且 `IdempotencyLedger.duplicate_seen` 与重投数一致。故障注入测试使用 1% ACK 丢失验证重投和账本抑制路径；生产实现应把幂等账本落到 Redis、数据库唯一键或 WAL，因为进程内账本不能跨重启保留去重状态。

## 7. 监控、告警与回滚

建议暴露以下指标：

| 指标 | 用途 | 告警/门禁 |
| --- | --- | --- |
| `prefetch_budget_target` | 当前目标未确认上限 | 高延迟模式应接近基础预算 30% |
| `prefetch_unacked_messages` | 实际未确认量 | 稳定窗口应 ≤ 目标；持续超过目标说明 ACK/处理堵塞 |
| `prefetch_controller_mode` | `normal/high` | 高延迟模式持续超过 5 min 需检查上游 |
| `upstream_fetch_latency_ms` / EWMA | 控制输入 | 进入高延迟阈值 |
| `message_delivery_p99_ms` | 投递 SLO | > 120 ms 持续 1 min 触发回滚 |
| `process_resident_memory_bytes` | RSS | > 340 MiB 预警，> 384 MiB 门禁失败 |
| `consume_throughput_per_s` | 吞吐 | 相对基线降幅 > 10% 持续 5 min 告警/回滚 |
| `message_duplicate_delivery_rate` | 重复率 | ≥ 0.01% 立即告警并检查幂等存储 |
| `ack_loss_total` / `lease_renew_failed_total` | 重投来源 | 突增时排查网络、Broker 和 GC |
| `idempotency_dedup_total` | 去重命中 | 与重复投递数对齐，确认副作用未重复 |

灰度步骤：

1. **影子模式**：控制器只计算并记录建议预算，不修改真实 prefetch；用至少一个高峰窗口验证延迟阈值和推荐值。
2. **单消费者实例**：开启动态预算，观察 30 min，重点看切换瞬间的 p99、RSS 和实际未确认曲线。
3. **5% 实例灰度**：覆盖完整高峰，验证高延迟阶段目标降到 300/1000 量级且吞吐保留率 ≥ 90%。
4. **全量灰度**：保留 feature flag `dynamic_prefetch_budget`，支持秒级回退到固定基础预算。
5. **回滚条件**：p99 > 120 ms、RSS > 384 MiB、重复率 ≥ 0.01% 或吞吐降幅 > 10% 任一持续超过观察窗口，自动关闭动态调整并恢复固定预算。

## 8. 验收结果与复现命令

运行单元测试：

```bash
python3 -m unittest discover -s tests -v
```

运行确定性基准并生成报告：

```bash
python3 -m prefetch_runtime.benchmark
```

使用独立门禁复核报告：

```bash
python3 tools/prefetch_slo_gate.py --report reports/dynamic-prefetch-report.json
```

对线上 Prometheus 或扁平指标执行门禁：

```bash
python3 tools/prefetch_slo_gate.py --metrics-url http://127.0.0.1:9100/metrics
python3 tools/prefetch_slo_gate.py --metrics-json metrics.json
python3 tools/prefetch_slo_gate.py --pid "$(pgrep -f message-consumer | head -1)"
```

本次环境实测（Python 3.14.4，虚拟时钟，种子 `20261211`）：

| 验收项 | 实测 | 门槛 | 结论 |
| --- | ---: | ---: | --- |
| 自适应高延迟投递 p99 | 88 ms（饱和压测 90 ms） | ≤ 120 ms | PASS |
| 全场景 RSS 峰值 | 约 118 MiB（运行间有分配器波动） | ≤ 384 MiB | PASS |
| 高延迟吞吐保留率 | 99.98% | ≥ 90% | PASS |
| 最大自适应场景重复投递率 | 约 0.0010% | < 0.01% | PASS |
| 高延迟目标预算降幅 | 70.00%（1000 → 300） | ≥ 70% | PASS |
| 稳定窗口实际未确认降幅 | 70.13%，稳定最大值 300 | ≥ 70% | PASS |
| 单元/仿真测试 | 15/15 通过 | 全绿 | PASS |

完整机器可读结果见 `reports/dynamic-prefetch-report.json`。仿真用于验证控制逻辑和 SLO 边界，上线前仍需用生产影子流量和故障注入做真实 Broker、真实 RSS 与持久化幂等存储验收。

## 9. 代码地图

- `prefetch_runtime/controller.py`：`BudgetConfig`、`PrefetchBudgetController`、滞回状态和信用计算。
- `prefetch_runtime/ledger.py`：消息身份、幂等账本、TTL/容量淘汰。
- `prefetch_runtime/metrics.py`：p99 百分位、RSS 读取、分窗口指标。
- `prefetch_runtime/engine.py`：虚拟时钟消费仿真和故障重投模型。
- `prefetch_runtime/gates.py`：SLO 判定规则。
- `prefetch_runtime/benchmark.py`：三场景基准编排与 JSON 报告。
- `tools/prefetch_slo_gate.py`：报告/JSON/Prometheus/PID 门禁 CLI。
- `tests/`：控制器、账本、仿真 SLO、报告门禁测试。

## 10. 生产集成注意事项

- 将 `PrefetchBudgetController.update()` 的输入替换为真实 Broker fetch latency 指标；控制周期可从仿真的 20 ms 调整为 250 ms–1 s。
- 将 `target_budget` 映射到客户端/ Broker 的 `maxUnacked`、`prefetchCount` 或等价信用参数；不要只改本地队列长度而不通知 Broker。
- 对 Kafka 类协议可映射到 `max.in.flight`、fetch 批次和分区级信用；对 RabbitMQ 可映射到 `basic.qos(prefetch_count)`；对 Pulsar/RocketMQ 使用对应 receiver queue / in-flight 上限。
- 幂等账本需要跨进程重启持久化；参考实现的内存账本只用于算法验证和单进程语义演示。
- 容器应设置 cgroup 内存上限和 RSS 监控；JVM/Go 运行时需把堆外内存和分配器峰值计入 384 MiB 预算。
- 所有阈值和灰度比例通过配置中心下发，保证异常时可秒级回退到固定预取预算。
