# 幂等键存储跨集群迁移参考方案

本仓库包含面向以下约束的设计文档和无第三方依赖的 Python 参考模型：

- 同一请求指纹跨集群继续去重，重复物理副作用为 `0`
- 1 亿个键在 `30` 分钟内迁完
- 全局切换不超过 `5` 秒
- 请求新增延迟预算 `30ms`
- 迁移期额外存储不超过 `20%`
- 已成功请求只重放响应，不重新执行副作用

## 文档

- [`docs/idempotency-key-cluster-migration.md`](docs/idempotency-key-cluster-migration.md)：完整架构、协议、迁移流水线、容量预算、切换/回滚和生产 Runbook
- [`artifacts/gate-report.json`](artifacts/gate-report.json)：最近一次 SLO 门禁报告

## 验证

```bash
PYTHONPATH=. python3 -m unittest discover -s tests -v
python3 -m idempotency_migration.gate --output artifacts/gate-report.json
```

门禁当前结果：全部检查通过。参考仿真给出的关键数字为迁移 `24.85min`、峰值额外存储
`18.27%`、全局切换 `4730ms`、新增延迟 p99 `16.559ms/max 29.066ms`，以及 125 个故障和
竞态场景下重复物理副作用 `0`。这些是可执行容量模型结果；生产上线前需用真实集群指标校准。

## 代码结构

- `idempotency_migration/model.py`：请求规范化指纹和幂等记录模型
- `idempotency_migration/protocol.py`：CAS claim、租约接管、成功提交和崩溃恢复
- `idempotency_migration/migration.py`：分片波浪迁移与存储/时间仿真
- `idempotency_migration/cutover.py`：5 秒切换时序预算
- `idempotency_migration/latency.py`：30ms 延迟模型
- `idempotency_migration/correctness.py`：零重复副作用故障注入场景
- `tests/test_idempotency_migration.py`：单元测试和 SLO 阈值测试
