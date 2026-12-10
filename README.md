# WAL 在线容量扩展

一个无第三方依赖的 Go 参考实现：持续写入时可提高 WAL 容量，已提交记录不搬迁、不重写，重启后仍只恢复完整持久记录。

## 验收结果

本机 Linux / 16 并发写 / 20 万条 256 B 记录 / 真实 `fsync` / 崩溃后重启核验：

| 约束 | 目标 | 实测 |
| --- | --- | --- |
| 已确认写丢失 | 0 | 0 / 200,000 |
| 部分可见记录 | 0 | 0 / 200,000 |
| 单次扩容耗时 | <= 10 s | 0.123 ms |
| 吞吐保留 | >= 基线 80% | 98.6% |
| 扩容期新写排队 | <= 500 ms | 1.009 ms |
| 临时空间 / 有效数据 | <= 5% | 0% |

基线 `844,941 rec/s`，12 次在线扩容期间 `833,116 rec/s`。完整报告见 `artifacts/benchmark.json`，可用 `go run ./cmd/walbench` 复现。

## 核心设计

- **提交即持久**：写请求进入组提交批次；帧、段尾和必要目录元数据 `fsync` 完成后，才推进 `durableSeq` 并唤醒对应 `Append`。
- **只扩展不搬迁**：容量是一份双槽 `CAPACITY` 清单。`Expand` 只写另一个槽并同步，每次追加一段新记录仍落在原有段或新建段尾部，已提交段保持原 inode 和字节内容。
- **原子容量切换**：两个 64 B 槽各自带 generation 与 CRC32C。崩溃时读最高合法 generation；半写槽被忽略，旧容量仍可恢复，已提交 WAL 数据不受影响。
- **顺序不可越过**：容量检查、LSN 分配、帧编码和入队在同一临界区完成，后分配序号不可能先落盘。
- **不可见未提交尾部**：`ReadCommitted` 在调用开始时截取 durable watermark，只回放 `seq <= watermark` 的完整 CRC32C 记录；崩溃留下的半帧在恢复时被截断。
- **重复元数据不复制数据**：扩容不创建数据副本；活动段按实际写入惰性增长，不预分配大块空闲空间，因此扩容临时字节为 0。

完整格式、状态机与崩溃矩阵见 [docs/design.md](docs/design.md)。

## 使用

```go
opts := walcap.Options{
    Dir:                  "/var/lib/example/wal",
    InitialCapacityBytes: 64 << 20,
    ExpandStepBytes:      16 << 20,
    AutoExpand:           true,
    SegmentBytes:         8 << 20,
}
w, err := walcap.Open(opts)
if err != nil {
    return err
}
defer w.Close()

// 返回成功时，记录及定位它的段元数据已经 fsync。
seq, err := w.Append(context.Background(), []byte("payload"))

// 也可以由外部磁盘扩缩容流程在线触发；旧段不重写。
result, err := w.Expand(64 << 20)
```

恢复并只读取持久前缀：

```go
err = w.ReadCommitted(context.Background(), func(seq uint64, payload []byte) error {
    replay(seq, payload)
    return nil
})
```

关键语义：

- `Append` 成功返回 => 该序号已持久化且属于连续持久前缀。
- 容量不足时 `Append` 最多等待 `MaxQueueWait`（默认 500 ms），超时返回 `ErrCapacityTimeout`，且不会形成已确认写。
- 已入队请求不会因调用方 context 取消而丢弃；取消只截断尚未获得容量的等待。
- `Expand` 成功返回 => 新容量已写入合法清单槽并同步；失败时旧容量和所有已提交记录保持可恢复。
- `Crash` 只用于故障模拟：停止写协程且不封尾，已有成功 `Append` 仍可恢复。

## 验证

```bash
go test ./... -count=1
go test -race ./... -count=1
go run ./cmd/walbench -out artifacts/benchmark.json
```

测试覆盖持续写中扩容、自动扩容与容量持久化、并发已提交读、崩溃后半帧尾、封尾段中段 CRC 损坏拒绝、容量等待上限、清单槽崩溃回退，以及扩容前后已提交段 SHA-256 不变。

## 文件

- `wal.go`：打开、恢复、活动段复用与段文件管理。
- `writer.go`：组提交、顺序入队、容量等待、封尾与崩溃停止。
- `expand.go`：在线容量切换。
- `manifest.go`：双槽原子容量清单。
- `format.go` / `scan.go`：记录、段、清单格式与恢复扫描。
- `read.go` / `stats.go`：持久前缀回放和验收指标。
- `cmd/walbench`：基线/扩容对照基准与 JSON 门禁。

## 边界

- 这是单进程、单写协程参考实现；不包含跨进程 fencing、副本复制或 WAL 归档裁剪。
- 零丢失依赖底层文件系统正确执行 `fsync`、`WriteAt` 和目录同步；若存储设备本身会丢弃已同步数据，需要副本或上层复制日志补足。
- 容量按记录帧字节计，不含段头、段尾和 128 B 清单元数据；这些常驻元数据不属于扩容临时空间。
