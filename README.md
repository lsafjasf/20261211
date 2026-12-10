# 20261211

监听端口在线换代演示：常驻 supervisor 持有单个监听 socket，worker 代际通过
`SCM_RIGHTS` 接收同一描述符，支持零监听中断的在线交接。设计细节见
`docs/design.md`。

## 运行

```bash
# 启动 supervisor（首个 worker 代际随之拉起）
go run ./cmd/handover -addr 127.0.0.1:8080 -service-ms 5

# 另一个终端：触发一次换代
kill -HUP <pid>

# 压测期间可反复换代；请求会由不同 generation 处理且不重复
curl -s 127.0.0.1:8080/echo -d '{"id":"1"}'
```

## 测试

```bash
go test ./...                      # 全部测试（含 SLO 集成测试）
go test -race ./...               # 竞态检测（SLO 用例自动跳过）
go test -run TestRotationSLOs -v  # 查看失败率/排队/切换/句柄实测值
```

SLO 集成测试在持续 64 路压测下执行 4 次换代，断言：建连失败率 < 0.1%、
重复处理为 0、切换 ≤ 3 s、p99.9 排队 ≤ 500 ms、句柄峰值 ≤ 基线 120%。
