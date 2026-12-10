# Dynamic Prefetch Budget Runtime

消息消费运行时的上游延迟自适应预取预算参考实现。高延迟时将未确认消息上限从
`1000` 收缩到 `300`（下降 `70%`），并通过有界队列、Worker 并发、租约 ACK 和
幂等账本控制投递 p99、RSS、吞吐降级与重复投递率。

## 快速验证

```bash
python3 -m unittest discover -s tests -v
python3 -m prefetch_runtime.benchmark
python3 tools/prefetch_slo_gate.py --report reports/dynamic-prefetch-report.json
```

仅使用 Python 3.10+ 标准库，无需安装第三方依赖。基准会写入
`reports/dynamic-prefetch-report.json`，退出码为 `0` 表示全部 SLO 门禁通过。

## 需求映射

| 要求 | 实现/验证 |
| --- | --- |
| 根据上游延迟调整未确认量 | `prefetch_runtime/controller.py` 的 EWMA + 线性映射 + 滞回状态机 |
| 高延迟未确认量下降 70% | `base_budget=1000` 时高延迟目标为 `300`；饱和仿真稳定最大值 `300` |
| 投递 p99 ≤ 120 ms | 基准高延迟窗口实测 `88 ms`，测试断言 ≤ `120 ms` |
| RSS ≤ 384 MB | `/proc/self/status` 采样；全场景峰值约 `118 MiB` |
| 吞吐可降 ≤ 10% | 自适应/静态高延迟吞吐保留率约 `99.98%`，门禁下限 `90%` |
| 重复投递率 < 0.01% | ACK 丢失/重投仿真 + `IdempotencyLedger`；最大自适应场景约 `0.0010%` |

## 目录

- `docs/dynamic-prefetch-budget.md`：完整设计、SLO 口径、灰度、监控、回滚和生产集成。
- `prefetch_runtime/controller.py`：动态预算控制律与信用计算。
- `prefetch_runtime/ledger.py`：消息幂等账本。
- `prefetch_runtime/engine.py`：可复现虚拟时钟消费仿真。
- `prefetch_runtime/benchmark.py`：三场景基准与 JSON 报告。
- `prefetch_runtime/gates.py`：SLO 判定规则。
- `tools/prefetch_slo_gate.py`：报告、JSON、Prometheus、PID 门禁 CLI。
- `tests/`：15 项单元与仿真测试。
- `reports/dynamic-prefetch-report.json`：本次基准结果。

## 线上指标门禁

```bash
python3 tools/prefetch_slo_gate.py --metrics-url http://127.0.0.1:9100/metrics
python3 tools/prefetch_slo_gate.py --metrics-json metrics.json
python3 tools/prefetch_slo_gate.py --pid <consumer-pid>
```

该仓库提供的是可运行控制律、仿真验证和门禁工具；接入真实消息中间件时，需要把
控制器输出映射到 `prefetch_count`/`maxUnacked`/in-flight 信用，并使用持久化幂等存储。
