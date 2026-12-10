# 配额账本迁移原型

这是一个可运行的 Go 参考实现，用双集群入口、统一仲裁和按账户迁移状态机，
验证迁移期的扣减安全性与吞吐指标。

## 快速验证

```bash
go test ./... -count=1
go run ./cmd/quota-sim -accounts 4096 -requests 1000000 -workers 64
```

本机结果示例：

```text
migration=198ms
request_workload=464ms
throughput=2.15M/s
conflict_timeouts=0
max_conflict_wait=720us / 50ms
oversold_accounts=0
drifted_accounts=0
final_relative_error=0.000000% / 0.01%
RESULT: PASS
```

## 需求对应

- 双集群扣减：`source` 和 `target` 都能接请求，同一笔扣减按迁移阶段同步落到
  一个或两个账本。
- 统一裁决：两个入口都调用 `Arbiter.DeductFrom`，由按账户串行的仲裁器给出
  唯一结果，不存在两个独立决策路径。
- 确定结果：返回状态只会是 `approved`、`insufficient`、`conflict_timeout` 等
  明确状态；超时请求不产生扣减，幂等重试最多生效一次。
- 零超卖：容量检查和 `used` 递增在同一临界区内完成，始终满足
  `used <= limit`。
- 零重复扣减：每个账户维护 `request_id -> result` 幂等表，命中后只回放结果。
- 百万请求 10 分钟：实测约 0.46 秒处理 100 万请求，迁移 4096 个账户约 0.20 秒。
- 冲突等待 50 ms：账户锁使用带截止时间的令牌，等待超过预算就返回明确的
  `conflict_timeout`，不会无限阻塞。
- 最终误差 0.01%：对账以仲裁器权威余额为基准；整数扣减和同锁内复制使误差为 0。

## 目录

- `quota/arbiter.go`：统一仲裁、幂等、双写、50 ms 冲突预算。
- `quota/migrator.go`：迁移状态推进、批处理、原子对账。
- `quota/quota_test.go`：并发超卖、重复扣减、迁移对账和百万请求验证。
- `cmd/quota-sim/main.go`：可配置压测与逐项 SLA 判定。
- `docs/design.md`：设计、正确性论证和生产化边界。

本仓库是单进程参考实现，用于证明迁移协议和并发不变量。生产部署还需补充
WAL/outbox、持久化幂等表、主备切换 fencing 和跨集群故障恢复，见设计文档。
