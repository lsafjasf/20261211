# 20261211

Repository initialized for 20261211.

## 死信保留服务迁移方案

- 方案与运行手册：`docs/MIGRATION.md`
- 迁移工具包：`dlq_migration/`（快照拷贝 + outbox 增量追踪 + 全量对账）
- 测试：`python3 -m unittest discover -s tests`
- 百万级基准：`python3 -m dlq_migration.cli bench --count 1000000`
