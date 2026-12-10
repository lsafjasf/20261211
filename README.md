# WAL 混合写入公平调度

纯 Go 标准库实现的 WAL：在 16 个 4 KiB 小写入者持续以 200 req/s 提交、
2 个 512 KiB 大写入者持续以 40 req/s 提交的混合压力下，通过“按写入者环形
轮询 + 大请求分块让位 + 组提交”保证小请求不被大请求长期阻塞。

## SLO 与实测

验收脚本 `tools/run_acceptance.sh` 会运行格式化、`go vet`、普通测试、
`-race` 测试、9840 个请求的 3 秒混合负载和 1 秒 fsync 冒烟。

调度隔离档（`-sync=false`，3 秒，报告见 `artifacts/wal-slo-report.json`）：

| 指标 | 门槛 | FIFO 基线 | Fair 实现 |
| --- | ---: | ---: | ---: |
| 任意写入者最大等待 | ≤ 2 s | 1.555 ms | 2.439 ms |
| 小请求 p99 | ≤ 80 ms | 0.796 ms | 0.601 ms |
| 总吞吐 | Fair ≥ FIFO 85% | 52.6 MiB/s | 52.6 MiB/s（比值 100.0%） |
| CPU 采样峰值 | ≤ 2 核 | 0.80 核 | 0.80 核 |
| 完成/恢复记录数 | 无丢失 | 9840/9840 | 9840/9840 |

真实 fsync 冒烟（1 秒，Fair，报告见 `artifacts/wal-sync-smoke.json`）：
3280/3280 完成，小请求 p99 = 7.203 ms，最大等待 = 9.552 ms，CPU 峰值
0.40 核，恢复 3280 条逻辑记录。

在多任务共享的 WSL 虚拟盘上，同步组提交会受到其他进程 writeback/fsync
抖动影响；`artifacts/wal-sync-3s-environment-report.json` 保存了一次高
噪声 3 秒运行：Fair 所有绝对延迟仍远低于门槛（最大 120.4 ms、小 p99
9.62 ms），吞吐比为 87.1%，仍通过 85% 门禁。低噪声同步运行的吞吐比约
100%，因此验收脚本用 `-sync=false` 稳定测量调度公平性，另用短同步档
验证持久化路径。

## 核心设计

- **分块帧协议**：每个调度片是一个独立 `WLC1` 帧，包含 writer、逻辑记录
  `Seq`、`chunkIndex/chunkCount`、总长度、块长度和 CRC32。大请求被切成
  默认 32 KiB 的块；不同写入者的块可以物理交错，恢复时按 `Seq` 重组并
  校验，避免“为了公平交错写入但无法恢复连续记录”。
- **写入者级 RR**：`fairScheduler` 为每个 writer 维护 FIFO 块队列和一个
  环形队列。worker 每轮只取一个 writer 的队首块；写完后该 writer 若还有
  块，就回到环尾。两个 512 KiB 请求各需 16 个块，因此每一轮都会让 16 个
  小写入者至少获得一次服务。
- **FIFO 对照模式**：`ModeFIFO` 使用全局块 FIFO，保持相同分块帧和组提交
  参数，只取消 writer 间轮转，作为吞吐基线。
- **组提交**：单 worker 顺序写块；按 `SyncBytes=1 MiB`、
  `SyncInterval=5 ms`、队列排空或 `Close` 触发一次 `file.Sync`，批量通知
  所有已完整写入的逻辑请求。`Append` 在对应请求的全部块进入同一提交批并
  fsync 后才返回。
- **无饥饿与关闭语义**：RR 环保证每个活跃 writer 每轮周期都有服务机会；
  `Close` 标记停止准入、唤醒 worker、排空全部队列、提交剩余批次并等待
  worker 结束后关闭文件。I/O 错误会通知所有排队和待提交请求，不会让调用
  方永久等待。
- **CPU 约束**：热路径只有一个 WAL worker；基准进程设置
  `GOMAXPROCS=2`，并用 `getrusage` 统计平均 CPU、用 `/proc/self/stat`
  每 25 ms 采样瞬时核数。库本身不启动后台压缩、轮询或额外 CPU 密集线程。

## 目录

```text
wal/
  config.go      # Config、Mode、默认值和校验
  frame.go       # WLC1 分块编码、CRC、扫描与逻辑记录重组
  request.go     # Append 请求及其有序分块
  scheduler.go   # Scheduler 接口
  fair.go        # 按 writer 轮转的公平队列
  fifo.go        # 全局 FIFO 基线队列
  wal.go         # Open/Append/Close/Stats
  worker.go       # 分片写入、组提交、排空和错误收敛
  *_test.go      # 调度、并发、恢复、关闭和撕裂尾测试
cmd/walbench/
  main.go        # CLI、SLO 判定和 JSON 报告
  runner.go      # 混合负载执行器
  cpu_linux.go   # rusage 与 /proc CPU 采样
  cpu_other.go   # 非 Linux 桩
tools/run_acceptance.sh
artifacts/
  wal-slo-report.json
  wal-sync-smoke.json
  wal-sync-3s-environment-report.json
```

## 快速运行

```bash
# 单元测试和竞态检测
go test ./... -count=1
go test ./wal -race -count=1

# 一键验收（测试 + race + 3s 调度 SLO + 1s fsync 冒烟）
bash tools/run_acceptance.sh

# 直接运行默认同步混合基准（FIFO 与 Fair 各 3 秒）
go run ./cmd/walbench -duration 3s

# 只测调度器，关闭 fsync，输出机器可读报告
go run ./cmd/walbench -duration 3s -sync=false \
  -report artifacts/wal-slo-report.json

# 调整负载，例如更强的大请求流
go run ./cmd/walbench \
  -small-writers 16 -small-kb 4 -small-interval 5ms \
  -big-writers 2 -big-kb 512 -big-interval 25ms \
  -chunk-bytes 32768 -duration 5s
```

基准默认负载与题目口径一致：16 个小写入者各发 4 KiB、节拍 5 ms
（200 req/s）；2 个大写入者各发 512 KiB、节拍 25 ms（40 req/s）。
每个 writer 的等待时间从调用 `Append` 前计时到持久化完成返回；小请求
p99 对全部 4 KiB 样本排序计算。任一 writer 的最大等待、每个 writer 的完成
计数和恢复记录数都会写入 JSON 报告。

## 库 API 示例

```go
package main

import (
	"fmt"
	"walfair/wal"
)

func main() {
	cfg := wal.DefaultConfig("/var/lib/wal/segment.wal")
	cfg.Mode = wal.ModeFair
	cfg.ChunkBytes = 32 << 10

	w, err := wal.Open(cfg)
	if err != nil {
		panic(err)
	}
	defer w.Close()

	if err := w.Append("writer-7", []byte("hello WAL")); err != nil {
		panic(err)
	}

	records, err := wal.Recover(cfg.Path)
	if err != nil {
		panic(err)
	}
	fmt.Println("recovered", len(records), "records")
}
```

`Config.Sync` 默认为 `true`，即 `Append` 成功返回表示请求所有块已经过组提交
fsync。需要单独压测调度路径时可设置 `Sync: false`；该模式仍执行完整帧
写入、CRC 和恢复重组，只是跳过 fsync。
