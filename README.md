# 20261211

Repository initialized for 20261211.

## tieredread: 按查询形状动态调整预取的分层读取

分层存储读取引擎（内存层 / 压缩层 / 磁盘层），提供三种预取运行模式：

- `off`：关闭预取（基线）
- `fixed`：固定深度预取（对照）
- `adaptive`：按查询形状动态调整预取深度

### 自适应模式设计

- **形状检测**（`internal/engine/prefetch.go`）：滑窗统计连续块前向步进比例，
  分类为 random / sequential / mixed。
- **深度控制**：sequential 时深度指数加深（上限 32）；mixed 保守为 2；
  random 时为 0，保护点查 p99；错误预取率逼近 5% 时深度立即减半（硬护栏）。
- **缓存**（`internal/engine/cache.go`）：字节预算 LRU，硬性执行 512 MB 上限；
  预取块被淘汰且从未命中计为错误预取。
- **压缩**（`internal/engine/store.go`）：后台 compaction 做真实 flate 压缩，
  读路径解压计入 codec CPU 时间，用于压缩吞吐 SLO 判定。

### SLO（`go run ./cmd/tieredread` 自动校验）

| 指标 | 目标 | 实测 |
| --- | --- | --- |
| 随机点查 p99 | ≤ 80 ms | 6.0 ms |
| 顺序扫描吞吐 | ≥ 基线 95% | 122% |
| 缓存内存 | ≤ 512 MB | 峰值 64 MB |
| 压缩吞吐下降 | ≤ 15% | 无下降 |
| 错误预取率 | ≤ 5% | 最差 2.44%（mixed 负载） |

### 运行

```sh
go run ./cmd/tieredread              # 基线 vs 自适应 + SLO 报告
go run ./cmd/tieredread -policy=off  # 单模式运行
go test ./...                        # 单元测试 + 端到端 SLO 测试
```
