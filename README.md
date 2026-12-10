# LockGuard：锁竞争黑盒定位与在线路径隔离

本项目是一个纯 Python 3.10+ 标准库实现的参考系统，覆盖题目要求的完整闭环：

- 只消费服务可观测的请求时序（路径、到达/完成时间、端到端延迟；可选队列与处理时长拆分），不读取锁内部状态或调用栈。
- 用滚动窗口、多信号合取、跨评估确认和根路径归因，定位反复长持有锁的 API 路径。
- 检测确认后立即激活按路径隔离控制器，对问题路径做有界节拍/延迟限流；健康路径在仿真调度中保持优先。
- 提供确定性 FIFO 锁竞争仿真、大规模 campaign、`unittest` 回归和 JSON SLO 门禁。

## 快速验证

```bash
python3 -m unittest discover -s tests -v
python3 run_slo_check.py
python3 run_slo_check.py --quick
python3 run_demo.py
```

默认门禁会运行 80 个重复长持有场景、40 个单长持有 SLO 场景和 48 个健康对照，并生成
`artifacts/lockguard-report.json`。退出码为 `0` 表示全部门禁通过。

最近一次默认 campaign 的实测结果：

| 要求 | 门禁结果 | 实测 |
| --- | --- | --- |
| 检测召回率至少 95% | `recall >= 0.95` | 120/120 = 100% |
| 错误结果为零 | 错归因、健康误报均为 0 | 错归因 0；48 个健康对照误报 0 |
| 隔离 5 秒内生效 | 最大激活延迟 ≤ 5000 ms | 最大 1083.0 ms，p95 959.0 ms |
| 被隔离请求可延迟 200 ms | 控制器延迟上限 ≤ 200 ms | 最大 200.0 ms |
| 健康请求 p99 < 120 ms | 隔离保护窗口 p99 最大值 < 120 ms | 最大 40.25 ms，中位 34.26 ms |
| 无隔离对照 | 仅用于说明故障影响 | 竞争窗口健康 p99 最大 626.4 ms、中位 334.1 ms |

另外执行过 500 场景放大 campaign（300 重复 + 100 单事件 + 100 健康对照）：
400/400 故障正确归因，200 个健康/对照场景零误报，最大激活延迟 1155.6 ms，门禁全部通过。

## 目录结构

- `lockguard/model.py`：观测样本、窗口特征、检测结果和隔离状态模型。
- `lockguard/metrics.py`：确定性百分位与延迟统计。
- `lockguard/detector.py`：滚动窗口特征、多信号合取、重复确认和根路径评分。
- `lockguard/isolation.py`：线程安全的按路径隔离控制器与 200 ms 有界准入延迟。
- `lockguard/guard.py`：检测器与控制器的生产接线门面 `LockGuard`。
- `sim/traffic.py`：确定性流量、路径负载、长持有注入和场景计划。
- `sim/engine.py`：Tick/FIFO 混合仿真、健康优先调度和可选节拍门。
- `sim/runner.py`：请求时间线、运行选项和场景结果模型。
- `sim/evaluate.py`：campaign 生成、指标计算和六项 SLO 门禁。
- `run_slo_check.py`：命令行门禁入口。
- `tests/`：控制器、检测器、接线门面和 campaign/CLI 回归测试。
- `docs/design.md`：算法、时序、失败模式、灰度与回滚设计。

## 生产接入方式

```python
from lockguard import LockGuard, LockGuardConfig

guard = LockGuard(LockGuardConfig())

# 请求进入锁路径前
admission = guard.before_request(path, now_ms)
if admission.delay_ms > 0:
    time.sleep(admission.delay_ms / 1000.0)

try:
    with shared_lock:
        handle_request()
finally:
    guard.record(PathObservation.create(
        path=path,
        arrival_ms=arrival_ms,
        completion_ms=time.perf_counter() * 1000,
        queue_ms=queue_ms,
        handler_ms=handler_ms,
    ))

# 后台监控线程按 250 ms 节拍调用
detections = guard.evaluate(now_ms)
```

真实部署时，阈值应使用线上基线和 Prometheus/访问日志校准；本仓库的默认参数由确定性
campaign 校准，不依赖第三方库或网络。

## 结果复现

报告中的每个场景都带 `uid` 和 `seed`，例如 `repeat-001`、`single-long-001`、
`healthy-001`。`sim/traffic.py` 使用固定随机种子生成到达抖动和长持有时长，因此
`python3 run_slo_check.py` 的数字可重复。需要更小的本地冒烟集可运行
`python3 run_slo_check.py --quick`。
