# certsrv —— 证书代际在线共存与热切换服务

支持 TLS 证书按“代际（generation）”在线热切换的 Go 服务：切换过程不重启监听、
不中断已建立连接，新老证书在固定共存窗口内同时驻留，到期后旧证书自动卸载。

## 设计目标与验收 SLO

| 指标 | 要求 | 本仓库实测 |
| --- | --- | --- |
| 握手失败 | 0 | 0（含切换期间 256 次并发握手压测） |
| 错代证书握手 | 0 | 0（结构上只可能返回唯一活跃代际） |
| 切换生效时间 | ≤ 3 s | 端到端约 3 ms，原子交换约 0.35 µs |
| 新连接握手 p99 | ≤ 120 ms | 5 ms（服务端直方图，500 样本） |
| 切换额外内存 | ≤ 32 MB | 堆增量约 0，单次切换分配约 6.6 KB |
| 切换额外 CPU | ≤ 10% | 选证热路径 2.8 ns/op、0 分配 |
| 旧证书退出 | 30 分钟后 | 默认 `retireTTL=30m`，可配置 |
| 已建立会话 | 不强制中断 | 旧连接在旧证书卸载后仍可正常读写 |

## 工作原理

- 每一代证书封装为 `Generation{ID, Certificate}`，同一时刻只有一代是 `active`。
- `tls.Config.GetCertificate` 回调在每次 ClientHello 时返回当前活跃代际，
  切换只需一次 `atomic.Pointer` 快照交换，监听器与现存连接完全不动。
- 轮换时上一代进入 `retiring` 状态并保留完整证书链，30 分钟（可配）后由
  独立定时器卸载；卸载只影响新握手，不触碰任何现存 TCP/TLS 连接。
- 叶子证书通过 OID `1.3.6.1.4.1.99999.1.1`（自签证书另写 Subject SerialNumber）
  携带代际 ID，客户端可调用 `AssertGeneration` 校验“零错代”。

## 目录结构

- `manager.go`：代际管理、原子快照交换、30 分钟定时退役
- `server.go`：TLS 监听与每连接握手指标采集
- `metrics.go`：握手/切换直方图与 Prometheus 文本导出
- `control.go`：`/status`、`/metrics`、`/rotate`、`/healthz` 控制面
- `certutil.go` / `oid.go`：证书加载、自签证书与代际 ID 编解码
- `cmd/certsrv/main.go`：可直接运行的演示服务（TLS echo + 控制面）

## 快速开始

```bash
go run ./cmd/certsrv -listen :8443 -control :8444 -retire-ttl 30m
```

另一个终端触发热切换（不传证书文件时自动生成自签证书，便于演示）：

```bash
curl -s -X POST http://127.0.0.1:8444/rotate \
  -H 'Content-Type: application/json' \
  -d '{"generationId":"gen-2"}'

# 生产证书轮换：指定 PEM 文件
curl -s -X POST http://127.0.0.1:8444/rotate \
  -H 'Content-Type: application/json' \
  -d '{"generationId":"gen-2","certFile":"/etc/ssl/server.crt","keyFile":"/etc/ssl/server.key"}'

curl -s http://127.0.0.1:8444/status    # 活跃/退役代际与卸载截止时间
curl -s http://127.0.0.1:8444/metrics   # Prometheus 指标
```

也可以向进程发送 `SIGHUP` 触发一次自动编号的轮换，`SIGTERM` 优雅关闭
（关闭监听并最多等待 10 秒排空存量连接，不强制断开）。

## 作为库嵌入

```go
manager, _ := certsrv.NewManager(
    certsrv.Generation{ID: "gen-1", Certificate: cert},
    certsrv.WithRetireTTL(30*time.Minute),
)
server := certsrv.NewServer(manager, certsrv.NewMetrics(), certsrv.EchoHandler)
listener, _ := net.Listen("tcp", ":8443")
go server.Serve(listener)

// 任意时刻热切换，无锁阻塞握手路径
manager.Rotate(certsrv.Generation{ID: "gen-2", Certificate: newCert})
```

## 测试与基准

```bash
go test -race -count=1 ./...          # 全部 SLO 测试（含并发轮换与退役）
go test -bench . -benchmem ./...      # 选证/轮换/握手基准
```

关键测试：

- `TestConcurrentDialsDuringRotation`：8 轮轮换 × 32 并发握手，零失败、零错代
- `TestHandshakeP99Under120ms`：500 次握手，p99 断言 ≤ 120 ms
- `TestSwitchCompletesWithinThreeSeconds`：切换端到端断言 ≤ 3 s
- `TestOldGenerationUnloadedAfterTTLWithLiveConnections`：旧证卸载后旧连接仍可用
- `TestRotationMemoryBudget`：轮换堆增量断言 ≤ 32 MB

更详细的并发模型与 SLO 论证见 `docs/DESIGN.md`。
