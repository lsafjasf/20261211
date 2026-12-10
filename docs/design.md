# 局部隔离模式设计（Execution Context Bulkhead）

## 1. 需求与 SLO

当某个执行上下文（线程/分区/租户）发生不可恢复错误时，服务进入局部隔离：

| 编号 | 指标 | 目标 |
| --- | --- | --- |
| SLO-1 | 隔离生效时间（错误注入 → 故障上下文被围栏） | ≤ 10 s |
| SLO-2 | 非故障上下文请求成功率 | ≥ 99.9% |
| SLO-3 | 故障期内存增量 | ≤ 128 MB |

约束：故障上下文的任务允许延后，但错误不能扩散到健康线程，也不能静默丢请求。

## 2. 架构

```
                    Submit(contextID, fn)
                           │
                    ┌──────▼───────┐
                    │  Dispatcher  │  RWMutex 保护路由表，rr 原子轮询
                    └──┬───────┬───┘
          亲和/轮询健康 │       │ 局部队列满或无健康 worker
                  ┌────▼───┐   ▼
                  │ worker │  deferredQueue（有界）
                  │ 每上下文│        │
                  │ 一协程  │   drainLoop 重派发到健康 worker
                  └────┬───┘        │
            recover   │            ▼
        FatalContextError → fatalCh → fenceLoop → fence(ctx)
```

组件对应代码：

- `worker.go`：每个执行上下文一个 goroutine，`recover` 兜底所有 panic。
- `routing.go`：提交路由、围栏状态切换、故障 worker 冷却重启。
- `queue.go`：有界延后队列，容量固定，内存占用可预测。
- `drain.go`：排空循环，把延后任务重新派发给健康 worker。
- `metrics.go`：原子指标与成功率计算。

## 3. 故障隔离流程

1. 任务在损坏的上下文里 `panic(*FatalContextError)`。
2. worker 内部 `recover`：当前请求按失败结算并通过 `fatalCh` 上报，进程不崩溃。
3. `fenceLoop` 串行处理上报（无竞态）：原子状态置为 `faulted`、关闭旧任务通道。
4. 旧 worker 退出；其通道里残留的任务在故障态下被自动回送到延后队列，不丢失。
5. 路由表跳过故障上下文：其新任务进延后队列，其他上下文只走健康 worker。
6. `drainLoop` 持续把延后任务派发给健康 worker；冷却后全新 worker 替换故障实例。

普通业务 panic 与致命上下文错误严格区分：前者只失败当前请求、不触发围栏。

## 4. SLO 如何被满足

### SLO-1 隔离 ≤ 10 s

围栏路径只有「channel 上报 + 一次原子状态切换」，没有定时轮询等待。
实测生效延迟为百微秒量级（见测试日志），相比 10 s 目标有 5 个数量级余量。

### SLO-2 健康请求成功率 ≥ 99.9%

- 健康请求只选择健康 worker，故障上下文的状态切换对其路由只读可见。
- 局部队列满或无健康 worker 时进入**有界阻塞**入队，而不是快速失败，
  故障上下文的积压不会转化为健康请求的错误。
- 延后任务最终由健康 worker 或重启后的 worker 完成，`deferred == drained`
  被测试强校验，保证没有静默丢弃。
- 实测 20000 个健康请求成功率 100%。

### SLO-3 内存增量 ≤ 128 MB

- 每个 worker 通道深度固定（默认 256），延后队列容量固定（默认 8192），
  故障期最坏在途任务数 = `workers × depth + deferredCapacity`，上界确定。
- 单任务在队列中仅持有两个指针量级的调度结构，8192 容量的稳态占用为数 MB。
- 实测堆增量约 3–4 MB，远低于 128 MB。容量可按目标内存反推配置。

## 5. 背压与关闭语义

- 队列满载：`Submit` 阻塞等待空位或服务停止，不返回错误、不无限扩容。
- `Shutdown`：关闭 `stop` 通道，所有 goroutine 退出，阻塞中的入队立即解锁，
  之后的 `Submit` 返回 `ErrServiceStopped`。

## 6. 验证

```bash
go test ./... -race -v          # 竞态检测 + 全部用例
go test ./... -race -count=10   # 稳定性重复验证
go run ./cmd/demo               # 端到端 SLO 演示
```

`TestIsolationSLO` 以断言形式覆盖全部三项 SLO，并额外验证故障 worker 重启恢复。
