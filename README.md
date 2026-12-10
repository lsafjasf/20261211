# 20261211

Repository initialized for 20261211.

## 执行上下文局部隔离服务

当执行上下文发生不可恢复错误时，按舱壁（bulkhead）模式隔离故障上下文，
其他线程继续服务；故障任务进入有界延后队列，待健康 worker 或重启后的
worker 重新派发，错误不跨上下文扩散。

### SLO

- 隔离 10 秒内生效（实测百微秒级）
- 非故障请求成功率 ≥ 99.9%（实测 100%）
- 故障期内存增量 ≤ 128 MB（实测约 3–4 MB）

### 结构

- `internal/bulkhead/`：调度器、worker、有界延后队列、指标、围栏与重启
- `cmd/demo/`：端到端演示，打印三项 SLO 的实测结果
- `docs/design.md`：架构与 SLO 论证

### 运行

```bash
go test ./... -race -v
go run ./cmd/demo
```
