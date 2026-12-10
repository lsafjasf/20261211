# 死信保留服务迁移方案（独立集群）

## 目标与约束

| 指标 | 要求 | 方案保障 |
| --- | --- | --- |
| 记录遗漏 | 0 | 快照 + outbox 增量追踪 + 全量对账 |
| 重投计数误差 | ≤ 0.01% | 逐条原值拷贝，校验器统计误差率 |
| 百万死信迁移时长 | ≤ 15 分钟 | 批量分块拷贝（≥ 1,112 条/秒即可达标，实测余量 >10x） |
| 消费者限速 | ≥ 50% 容量 | 令牌桶限速，factor 钳制在 [0.5, 1.0] |
| 迁移期间新增死信 | 立即追踪 | 写入同事务落 outbox，delta 循环追平 |

随迁移一起搬迁的元数据：**保留期限**（`retention_deadline`）、**重投计数**（`redelivery_count`）、**来源标签**（`source_labels`）。

## 迁移阶段

1. **准备**：目标集群建表；记录迁移开始的 outbox 水位 `seq0`。
2. **快照拷贝**：按主键分块扫描源库，批量幂等写入目标库（`INSERT OR REPLACE`），每块落检查点，可断点续传。
3. **增量追平**：从 `seq0` 起排空 outbox（upsert/delete），循环直到滞后 < 阈值。
4. **对账**：记录数相等；逐条内容哈希（含保留期限/重投计数/来源标签）一致；重投误差率 ≤ 1e-4。
5. **切流**：消费者保持 ≥50% 限速 → 短暂停写 → 最后一轮 delta → 校验通过 → 切到独立集群 → 解除限速。

## 零遗漏论证

- 快照开始前记录 outbox 水位 `seq0`；快照只拷贝 `seq0` 之前的存量。
- `seq0` 之后的一切变更（新增/更新/删除）由 outbox 完整覆盖，delta 阶段重放到目标。
- 写入与 outbox 追加在**同一事务**提交，不存在"写了主表漏了 outbox"的窗口。
- 目标端幂等 upsert，快照与 delta 重叠部分不会产生重复或丢失。
- 最终全量对账作为兜底，任何遗漏都会阻断切流。

## 使用

```bash
python3 -m dlq_migration.cli seed  --db source.db --count 1000000
python3 -m dlq_migration.cli migrate --source source.db --target target.db
python3 -m dlq_migration.cli verify  --source source.db --target target.db
python3 -m dlq_migration.cli bench   --count 1000000   # 端到端基准
```
