# 20261211

Repository initialized for 20261211.

## 运行时采样率热切换追踪库（hotswaptrace）

纯标准库实现的链路追踪库，支持采样率不重启热切换，保证在途请求链完整。

### 快速开始

```go
tr, _ := tracing.New(tracing.DefaultConfig(), tracing.WithExporter(exp))
defer tr.Shutdown()

// 编程式热切换：立即对后续新建 Trace 生效，在途 Trace 不受影响
_ = tr.UpdateConfig(tracing.Config{SampleRate: 0.5, BufferBytes: 64 << 20})

ctx, span := tr.Start(context.Background(), "request")
defer span.End()
```

基于配置文件的热切换（无需重启，约 200ms 内生效）：

```go
provider := tracing.NewFileProvider("tracing.json")
watcher := tracing.NewWatcher(tr.Store(), provider, 200*time.Millisecond)
go watcher.Run()
// 改写文件后周期性调用 tr.OnConfigRefreshed() 同步采样阈值
```

跨进程传播使用 W3C `traceparent` 头，见 `propagation_http.go` 与
`cmd/hotswap-demo`。

### 运行验证

```bash
go test -race ./...          # 功能 + 数据竞争 + SLO 断言
go test -bench=. ./...       # 热路径与工作负载基准
bash scripts/slo_bench.sh    # SLO 达标判定（CPU/吞吐/热切换）
go run ./cmd/hotswap-demo    # HTTP 服务，改写 tracing.json 观察热切换
```

### 文档

架构决策与四项 SLO 的机制、验证口径见 [DESIGN.md](DESIGN.md)。
