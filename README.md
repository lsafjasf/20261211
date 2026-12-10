# LSM 跨层冲突局部收敛计划

纯 Python 标准库实现的 LSM 点查冲突检测、局部收敛计划、独立校验和分批后台执行。
仓库同时提供确定性场景、单元/验收测试、基准 CLI 与 JSON 报告，可直接复现题目中的
四项硬指标和两项资源策略。

## 验收口径

| 要求 | 实现与验证 | 最新实测 |
| --- | --- | --- |
| 计划与真实最新版本一致率 100% | `CommitLog` 保存已提交最新版本；`PlanVerifier` 逐项核对 sequence、value、digest 和键集合 | 120k 档 768/768；200k 档 1500/1500 |
| 健康键误处理为零 | 检测器只对真实跨层异常生成动作；健康键集合单独生成空计划，并在收敛后全量读回 | 119,232 / 198,500 个健康键均为 0 误处理、0 收敛后失败 |
| 点查 p99 ≤ 100 ms | 分层有序 SSTable 二分索引 + 冲突键懒生成计划；计时只包裹 `engine.lookup` | 120k 档 p99 ≈ 0.0127 ms；200k 档 p99 ≈ 0.0111 ms |
| 后台可延后 5 分钟 | `PLAN_DELAY_SECONDS=300`；调度器在 `created_at + 300s` 前保持 waiting | 299s 不执行，300s 到期执行 |
| 可多用 20% CPU | `ResourcePolicy.additional_cpu_budget_fraction=0.20`；worker 分批并计量 CPU/wall | 768 动作 worker CPU ≈ 0.021s；1500 动作 ≈ 0.076s |
| 内存 ≤ 512 MB | `/proc/self/status VmRSS` 与 `ru_maxrss` 双口径采样；每批前检查内存预算 | 120k 峰值 ≈ 107.2 MiB；200k 峰值 ≈ 170.2 MiB |

## 核心语义

- `model.py`：记录、已提交版本、冲突证据、收敛动作、计划和查询结果等不可变/显式数据模型。
- `commitlog.py`：只追加提交日志与 `key -> 最新 CommittedVersion` 索引，是计划赢家的唯一事实源。
- `storage.py`：`MEM/L0/L1/L2` 分层和有序 `SSTable`，支持键二分、记录 ID 索引、逻辑退役、
  收敛层发布和压缩租约。
- `detector.py`：区分正常多层版本链与三类真实冲突：
  - `sequence_inversion`：高读优先级副本的 sequence 落后于已提交最新版本；
  - `payload_divergence`：相同 sequence 在不同层具有不同 payload digest；
  - `tombstone_conflict`：已提交删除被高层存活值遮蔽。
- `planner.py`：按排序键扫描冲突闭包，为每个冲突键生成且仅生成一个确定性收敛动作。
- `verifier.py`：独立核对动作目标、一致率、mismatch、missing keys 和 extra keys。
- `engine.py`：统一点查入口。健康键走正常分层读取；冲突键即时返回提交日志中的最新值，
  同时懒生成并登记局部计划，因此前台读结果不需要等待后台收敛。
- `worker.py` / `scheduler.py`：按 128 动作分批应用；旧副本逻辑退役，权威版本发布到
  最高优先级收敛层；调度器执行 300 秒延迟门槛并记录批次、字节估算、CPU、wall 和 RSS。
- `scenario.py`：固定种子生成健康键和三类冲突，供测试、演示和基准共用。
- `benchmarking.py` / `benchmark.py`：运行 120k/200k 规模工作负载，计算百分位延迟、
  正确性和资源门禁，输出与验收脚本相同结构的 JSON。

## 目录

```text
lsm_convergence/       # 库实现与基准编排
tests/                 # 9 个 unittest 用例，含 CLI 验收和篡改负向测试
benchmark.py           # 命令行基准入口
demo.py                # 不实际等待 5 分钟的端到端演示
tools/run_acceptance.sh# 测试 + 两档基准 + 演示的一键验收
artifacts/             # 机器可读报告和控制台记录
.tmp/                  # 本地临时日志与中间报告（已忽略）
```

## 快速运行

```bash
python3 -m unittest discover -s tests -v

python3 benchmark.py \
  --keys 120000 --conflicts-per-kind 256 \
  --samples 5000 \
  --report artifacts/lsm-convergence-report.json

python3 benchmark.py \
  --keys 200000 --conflicts-per-kind 500 \
  --samples 8000 \
  --report artifacts/lsm-convergence-stress-200k.json

python3 demo.py

bash tools/run_acceptance.sh
```

仅使用 Python 3.10+ 标准库，无需安装第三方依赖。基准任一门禁失败时 CLI 返回非零退出码。

## 公共 API 示例

```python
from lsm_convergence import ScenarioConfig, build_scenario, LocalConvergenceEngine, ConvergenceWorker, ResourcePolicy

scenario = build_scenario(ScenarioConfig(total_keys=120_000, conflicts_per_kind=256))
engine = LocalConvergenceEngine(scenario.tree, scenario.commit_log)
plan = engine.generate_plan()
verification = engine.verify_plan(plan, scenario.conflict_keys)
assert verification.consistency_rate == 1.0

result = engine.lookup(scenario.conflict_keys[0])
assert result.value == scenario.commit_log.latest(scenario.conflict_keys[0]).value

worker = ConvergenceWorker(scenario.tree, ResourcePolicy(batch_size=128))
worker_result = worker.run(plan)
assert worker_result.actions_failed == 0
```

最新机器可读结果见 `artifacts/lsm-convergence-report.json` 与
`artifacts/lsm-convergence-stress-200k.json`；控制台摘要见
`artifacts/lsm-convergence-console.txt`。
