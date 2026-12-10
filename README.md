# 内存表在线换代

一个无第三方依赖的 Go 参考实现，用于验证内存表在**频繁换代、后台落盘和持续写入同时发生**时仍保持确认语义。

## 目标与结果

| 约束 | 目标 | 实测（1.2M 写、16 并发、1000 次换代） |
| --- | --- | --- |
| 已确认写丢失 | 0 | 0 |
| 写 p99 | <= 120 ms | 0.127 ms |
| 连续换代 | 1000 次，无停顿放大 | 1000 次；尾段 p95 0.040 ms |
| 吞吐 | >= 基线 70% | 129.21% |
| 单进程 RSS | <= 1 GB | 501 MiB |

完整数据见 `artifacts/benchmark.json`。数字来自本机真实 WAL `fsync`、SST 落盘、重启恢复和逐键核验，不是模拟值；该轮数据量超过 128 MiB 活内存预算，同时覆盖了容量背压路径。同配置 5 轮中较慢一轮仍为 p99 0.373 ms、吞吐 102.8%、RSS 506 MiB。

## 核心设计

- **确认即持久化**：写请求进入 WAL 内存批次，后台对整批执行一次 `fsync`，只有覆盖该序号的同步完成后才返回成功。
- **换代不碰磁盘**：活动表在 `writeMu` 内完成 O(1) 指针交换，旧表进入不可变队列；换代路径不创建文件、不压缩、不等待 `fsync`。
- **读写无停顿**：`atomic.Pointer[view]` 发布 `active + immutables + ssts` 快照；读者无需等待后台落盘。
- **有界后台**：单个后台 worker 顺序落盘，保证 `flushedSeq` 单调；内存预算耗尽时新写等待落盘推进，而不是无限堆积。
- **可恢复**：SST 采用临时文件 + `fsync` + 原子 rename；WAL 段只在完整序号范围已进入 SST 后删除。
- **尾部容错**：崩溃造成的 WAL 半条记录会被识别为可丢弃尾部；中间损坏仍会明确报错，不会静默跳过确认写。

实现位于：

- `engine.go`：在线换代、组提交等待、后台队列和生命周期。
- `wal.go`：分段 WAL、CRC、恢复、按落盘水位裁剪。
- `sstable.go`：排序 SST、稀疏索引、点查和全量核验扫描。
- `memtable.go`：代际本地表与近似字节记账。

## 快速使用

```go
e, err := memtable.Open(memtable.Options{
    Dir:              "/var/lib/example/memtable",
    MemtableBytes:    8 << 20,
    MaxInMemoryBytes: 256 << 20,
    WALSegmentBytes:  64 << 20,
})
if err != nil {
    return err
}
defer e.Close()

// Put/Delete 返回时，记录已经完成 WAL fsync。
if _, err := e.Put([]byte("k"), []byte("v")); err != nil {
    return err
}

// 可主动触发在线换代；容量阈值也会自动触发。
if _, err := e.Rotate(); err != nil {
    return err
}
```

`Close()` 会把活动表交给后台落盘并等待队列清空；`Crash()` 用于模拟进程崩溃，不刷活动表，仅依赖已完成 `fsync` 的 WAL 恢复。

## 验证与基准

```bash
go test ./... -count=1
go test -race ./... -count=1
go run ./cmd/memtable-bench \
  -records 1200000 -writers 16 -rotations 1000 \
  -out artifacts/benchmark.json
```

基准先跑无主动换代的基线，再跑 1000 次主动换代；两项使用相同记录数、并发度和值大小。结束后重启引擎，通过 `Walk` 逐键核对所有成功返回的写。

吞吐比按进程内实测写入速率计算。`p99` 为每次 `Put` 从调用到确认返回的延迟。RSS 由基准进程每 5 ms 采样 `/proc/self/statm` 峰值得到。

## 边界

- 参考实现使用单落盘 worker 和点查线性扫描 SST 列表，未实现 compaction；适合验证在线换代语义，不是完整生产级 LSM。
- 零丢失依赖本地文件系统正确执行 `fsync`。若磁盘阵列本身违反持久化语义，需要依赖副本或提交日志复制补足。
- 基准结果与机器、文件系统和后台 I/O 有关；验收时应以同一环境下的基线比值和绝对门槛同时判断。
