# 检索服务双视图切换

一个基于 Go 标准库的检索切换实现，覆盖双倒排视图并行服务、确定性引流、结果一致性、p99 熔断、空间预算和旧视图回退保留。

## 约束如何落地

- 单请求单视图：`Router.Query` 只读取一次原子路由快照，按 `request_id` 的确定性哈希桶选择一个视图，不扇出、不在失败时暗查另一视图。
- 逐批放量：默认 5% 一批、共 20 批，8 秒内到达 100%，配置上限为 10 秒。
- 结果差异为零：两套逻辑视图使用同一份不可变倒排表和查询实现；启动前校验表指纹并逐词执行结果比对，指纹不同直接拒绝。
- p99 守护：查询延迟写入无锁环形采样器；灰度每批检查一次，样本数达标且 p99 超过 100 ms 时自动回退到旧视图。
- 空间预算：旧视图拥有倒排表，新视图共享不可变 postings 与文档文本，仅增加逻辑视图元数据，额外存储为 0，低于 25% 上限。
- 回退窗口：切换完成后旧视图标记只读，默认保留 30 分钟；窗口内 `POST /admin/rollback` 原子恢复 100% 旧视图流量，到期后拒绝回退。

## 运行

```bash
go run ./cmd/searchd \
  -addr 127.0.0.1:8080 \
  -docs testdata/docs.json \
  -ramp 8s \
  -retention 30m
```

查询：

```bash
curl 'http://127.0.0.1:8080/search?request_id=req-001&q=search&limit=10'
```

查看灰度状态、延迟和保留期：

```bash
curl http://127.0.0.1:8080/status
```

回退到旧视图：

```bash
curl -X POST http://127.0.0.1:8080/admin/rollback
```

`/status` 返回 `phase`、`new_weight_percent`、`old_read_only`、`old_retained`、`retention_deadline`、`p50_ms`、`p99_ms` 和请求计数。

## 验证

```bash
go test ./...
go test -race ./...
go test ./internal/rollout -run '^$' -bench BenchmarkQuery -benchtime=1s
```

测试覆盖查询语义、跨视图结果一致性、单请求单视图计数、灰度收敛、p99 熔断回退、旧视图保留与到期、HTTP 接口，以及 5000 文档下 20000 次并发查询的 p99 小于 100 ms 检查。

## 代码结构

- `internal/search`：不可变倒排表、查询、视图与一致性校验。
- `internal/rollout`：原子路由、批次放量、延迟采样、p99 熔断、保留与回退状态机。
- `internal/httpapi`：检索、状态和回退 HTTP 接口。
- `cmd/searchd`：服务启动与优雅退出。

当前实现为便于验证使用内存倒排表；接入生产索引时，只需让新实现满足 `rollout.View` 接口，并保证空间预算和指纹校验通过。
