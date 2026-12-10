# WAL GenFence：代际围栏写入者

一个无第三方依赖的 Go 1.23 参考实现，为 WAL 写入路径增加**代际围栏（generation fence）**。
迁移或恢复进入新代后，旧 `Token` 的提交必须被拒绝；已经 `fsync` 并确认的记录必须可恢复，
幂等重试只能返回同一 LSN，不能产生第二条 WAL 记录或不同确认。

## 题目契约与验证结果

默认 `go run ./cmd/walfence-check` 在本机生成 `artifacts/walfence-report.json`，九项门禁全部通过：

| 要求 | 代码门禁 | 默认规模实测 |
| --- | --- | --- |
| 旧代可见写为零 | fence 边界后不得出现 `generation != 新代` 的 Data 帧 | 0 |
| 重复确认为零 | 旧代探测成功数、幂等额外 WAL 帧、不同 LSN 应答均为 0 | 3840 次旧代/重复探测成功 0；重复帧 0；不同 LSN 0 |
| 围栏 2 秒内生效 | 最大 fence latency ≤ 2000 ms | 0.475 ms |
| 切换短暂拒写 ≤ 500 ms | 最大 fencing 拒写窗口 ≤ 500 ms | 0.475 ms |
| 正常吞吐 ≥ 基线 85% | guarded/baseline TPS 比值 ≥ 0.85 | 0.9971（13918.7 / 13959.8 writes/s） |
| 耐久记录不丢失 | 两轮 12000 写、12 轮混沌 campaign、1000 条恢复场景逐键核验 | missing/lost = 0 |
| 崩溃尾恢复 | 追加撕裂帧后重启，截断尾并恢复全部已确认记录 | torn=true，二次重启一致 |

上述数字来自容器内真实文件 WAL、`Write` + `Sync`、重启回放和 JSON 门禁；每次运行使用固定并发和
确定性键，但吞吐会随机器负载变化。慢盘工作区上的 `-quick` 冒烟也通过，最大拒写窗口约 12.3 ms，
吞吐比值大于 0.85。

## 快速验证

```sh
go test ./... -count=1
go test -race ./... -count=1
go run ./cmd/walfence-check
go run ./cmd/walfence-check -quick
```

默认验收运行两个各 12000 条、16 并发、128 B payload 的吞吐负载（gen1 基线与一次围栏后的 gen2 稳态），
以及 12 轮、每轮 16 个旧代写入者的并发迁移 campaign、200 个幂等键顺序/并发重试、1000 条跨 4 代记录加撕裂尾恢复。
常用参数包括 `-records`、`-writers`、`-cycles`、`-load-ms`、`-idempotency-keys`、
`-recovery-records`、`-dir`、`-out`、`-keep-data` 和 `-quick`。

## 库用法

```go
ctx := context.Background()
store, err := walfence.Open(walfence.DefaultConfig("/var/lib/wal-genfence"))
if err != nil {
    log.Fatal(err)
}
defer store.Close()

writer, err := store.AcquireWriter("writer-1")
if err != nil {
    log.Fatal(err)
}

// Ack 返回时，该批次已经 Write 并 fsync。
ack, err := writer.Commit(ctx, "request-id-001", []byte("record payload"))
if err != nil {
    log.Fatal(err)
}
_ = ack.LSN

// 迁移/恢复协调器提升代际并写入 Fence 边界。
fence, err := store.Fence(ctx, "online-migration")
if err != nil {
    log.Fatal(err)
}

// 旧 writer 仍持有 generation=1，后续提交返回 ErrStaleGeneration。
_, err = writer.Commit(ctx, "request-id-002", nil)
errors.Is(err, walfence.ErrStaleGeneration) // true

// 新写入者获取 fence.NewGeneration 对应的 Token。
newWriter, err := writer.Renew()
if err != nil {
    log.Fatal(err)
}
_, err = newWriter.Commit(ctx, "request-id-003", []byte("new generation"))
```

重启后 `Open` 回放 WAL 中最后一个 Fence 帧并恢复当前代；直接使用旧
`walfence.Token{WriterID: "writer-1", Generation: 1}` 提交同样会被拒绝。

## 实现要点

- **帧格式**：64 B 头 + WriterID/Key/Payload + CRC32C；头 CRC 与整帧 CRC 分离，帧内记录
  `LSN`、`Generation`、类型和幂等键。
- **组提交**：单个 committer 串行收集并发请求，按 `BatchWait` 或 `MaxBatch` 合并为一次
  `Write` 和一次 `Sync`；只有 fsync 成功后才完成全部 Ack，正常快路径只做原子代际读取。
- **围栏顺序**：`Fence` 先进入 `fencing` 状态，新提交立即得到 `ErrFenceInProgress`；
  committer 排空当前批次后追加并 fsync `Fence` 帧，再原子替换 `generation.json` 并发布新代。
  提交处理时还会再次比对 Token 代际，防止边界竞争把旧帧写到 Fence 之后。
- **幂等与重复确认**：`(WriterID, IdempotencyKey)` 映射到已持久化 Ack；同键并发请求共享
  inflight 完成事件。重试返回原 LSN 并标记 `Replayed=true`，但不会追加第二条数据帧。
- **恢复**：顺序扫描 WAL，校验 magic、长度和 CRC；最后一个不完整帧按撕裂尾截断，
  中间损坏明确报错；回放重建 LSN、当前代、去重索引和已确认记录。

## 目录

- `format.go`：WAL 帧编码/解码与 CRC。
- `scan.go`：顺序扫描、撕裂尾识别和恢复截断。
- `store.go`：打开恢复、Writer/Token、幂等表和提交入口。
- `committer.go`：组提交循环、批量持久化和围栏帧写入。
- `fence.go`：代际切换、拒写窗口和等待辅助。
- `metadata.go`：`generation.json` 临时文件 + fsync + 原子 rename + 目录 fsync。
- `store_test.go`：持久化、幂等并发、围栏拒绝、多代恢复和撕裂尾测试。
- `cmd/walfence-check/`：SLO campaign、负载、恢复演练、JSON 门禁和 CLI。
- `docs/design.md`：时序、失败模式、灰度与运行手册。

## 边界

这是单节点、标准库实现的可执行参考系统；零丢失以本地文件系统正确实现 `fsync` 为前提。
多副本场景还需要复制日志和 quorum 确认；本项目验证的是单 WAL 写入者代际围栏、幂等和恢复语义。
