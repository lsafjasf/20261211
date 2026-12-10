# 文件元数据目录换库在线双写迁移参考方案

面向读多写少场景的文件元数据目录迁移：迁移期新旧目录同时可查询，支持
在线双写、日志幂等追平、零缺失/零错配校验和原子路由切换。

## 硬约束

- 元数据缺失与路径错配均为 `0`
- 全局切换不超过 `12s`
- 百万项查询 p99 不超过 `200ms`
- 双写成本增幅不超过 `15%`（`dual_cost_ratio <= 1.15`）
- 临时空间不超过目录大小的 `10%`

## 代码结构

- `file_catalog_migration/paths.py`：词法路径规范化与投影校验
- `file_catalog_migration/model.py`：元数据行与变更事件模型
- `file_catalog_migration/store.py`：SQLite 目录、幂等日志、热拷贝与校验
- `file_catalog_migration/dualwrite.py`：双写路由、批量缓冲与成本基准
- `file_catalog_migration/coordinator.py`：迁移状态机、追平、预检与切换
- `file_catalog_migration/workload.py`：百万级种子数据与混合迁移流量
- `file_catalog_migration/gate.py`：11 项硬限制门禁（纯函数，可逐项验失败）
- `file_catalog_migration/demo.py`：端到端演示与报告生成 CLI
- `tests/`：16 个单元/集成测试
- `docs/file-catalog-dual-write-migration.md`：完整架构与生产 Runbook

## 验证

```bash
PYTHONPATH=. python3 -m unittest discover -s tests -v
python3 -m file_catalog_migration.demo --workdir /tmp/fc0039-full
```

百万项实测（见 `artifacts/catalog-migration-report.json`）：切换 `1.65s`、
查询 p99 `0.021ms`、双写成本 `1.020x`、临时空间占比 `0.015%`，
缺失/错配/写失败/双读不一致全部为 `0`，11 项门禁全部通过。
