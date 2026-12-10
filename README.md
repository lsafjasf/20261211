# 平滑滚动分段日志

`logdir` 是一个无第三方依赖的 Go 分段日志库，提供容量耗尽前的预分配滚动。每次成功返回的写入都已持久化；滚动先发布新段清单，再切换写入，旧段随后裁剪预分配尾部。

## 快速运行

```bash
mkdir -p .tmp
TMPDIR="$PWD/.tmp" go test -race -count=1 ./...
TMPDIR="$PWD/.tmp" go run ./cmd/logbench
```

`logbench` 默认写入 240000 条、每条 256 字节，随后关闭并重开目录，逐条校验顺序和内容，输出吞吐、恢复耗时、预分配成功率和磁盘比例。

## 使用

```go
log, err := logdir.Open(logdir.Config{
    Dir:            "/var/log/myapp",
    SegmentSize:    4 << 20,
    RollAt:         0.90,
    PreallocAt:     0.80,
    RetainSegments: 64,
})
if err != nil {
    panic(err)
}
defer log.Close()

// 单条写入：返回前已 fdatasync，崩溃后不会丢失。
pos, err := log.Append([]byte("durable record"))

// 高吞吐路径：整批编码为一次连续写，最后一次 fdatasync 后返回。
positions, err := log.AppendBatch([][]byte{
    []byte("record-1"),
    []byte("record-2"),
})
```

`AppendBatch` 若中途失败，已落盘前缀可能保留；重试时应使用业务记录 ID 去重。

## 约束落实

### 零写丢失

- `Append` 在返回前调用 `fdatasync`；`AppendBatch` 在最终 `fdatasync` 成功后才返回。
- 段文件预先分配，写入偏移稳定；每条记录带 magic、长度和 CRC32C。
- 换段顺序固定为：同步旧段 `->` 持久化 `CURRENT` 临时文件 `->` `fsync` `->` 原子 rename `->` 目录 `fsync` `->` 才允许写新段。
- 崩溃只会留下不完整的尾部帧；恢复时停在最后一个校验通过的记录，不承认未同步数据。

### 恢复不超过 10 秒

恢复读取 `CURRENT` 后只顺序扫描**当前活跃段**，已封存段信任清单中的已提交长度。默认活跃段 4 MiB，扫描为缓冲顺序读。

实测 `logbench` 的 240000 条记录、68 次换段场景，重开恢复约 2–4 ms；`TestRecoveryBudgetOnFullSegment` 对接近满段场景设置 10 秒硬断言。实际上限仍取决于存储设备。

### 段预分配成功率

- 活跃段到达 `PreallocAt`（默认 80%）时，提前创建并预留下一段。
- 每次预分配最多尝试 `PreallocRetries` 次（默认 12 次），间隔 10 ms；统计通过 `Stats.PreallocSuccessRatio` 暴露。
- 若换段时仍无可用后继段，写入在**任何新数据落盘前**返回 `ErrPreallocation`，因此不会以丢失已确认写入为代价继续写。

### 写入吞吐

- 同段批量写入合并为单次连续 `WriteAt` 和单次 `fdatasync`，避免逐记录系统调用。
- 段文件预分配，滚动工作发生在段边界，不在每次写入路径上做扩容。
- 性能预算与设备同步延迟强相关。`logdir/bench_test.go` 提供两个同机基准：`BenchmarkAppendBatch256`（完整滚动路径）和 `BenchmarkFramedFileSync256`（保留相同帧编码，去掉滚动与清单开销），用中位数比较即可验证 10% 预算。

### 额外磁盘不超过 5%

`Stats` 提供两种口径：

- `ExtraDiskRatio`：可回收尾部 + 清单，不含预分配后继段。
- `PhysicalOverheadRatio`：包含预分配后继段的全部物理超额，即 `(PhysicalBytes - DurableBytes) / DurableBytes`。

默认 `SegmentSize=4 MiB`、`RollAt=0.90`、`RetainSegments=64`。稳态最坏情况是活跃段刚切换、后继段已预分配：

```text
overhead <= 2 * SegmentSize / ((RetainSegments - 1) * RollAt * SegmentSize)
         = 2 / (63 * 0.90)
         = 3.53%
```

因此默认参数在 64 段稳态下留有余量。`logbench` 会同时检查额外磁盘比例和物理超额比例均不超过 5%。若把 `RetainSegments` 调得过低，需自行按上式确认比例。

## 磁盘格式

```text
CURRENT                  原子清单（JSON）
LOCK                     进程级 flock
seg-00000000000000000001.log
seg-00000000000000000002.log
```

记录帧：

```text
[magic u32][payload length u32][crc32c u32][payload ...]
```

换段流程：

1. 活跃段达到 80% 时预分配后继段。
2. 下次写入会越过 90% 时，同步旧段并原子切换 `CURRENT`。
3. 旧段变为不可变封存段，裁剪到已提交长度，释放可回收尾部。
4. 超过 `RetainSegments` 或 `RetainBytes` 的最旧封存段按清单顺序回收。

恢复流程：

1. 获取目录排他锁。
2. 读取并校验 `CURRENT`。
3. 顺序扫描活跃段，截断逻辑尾部。
4. 裁剪崩溃遗留的封存段尾部，删除未入清单的孤儿预分配段。
5. 持久化修复后的清单。

## 默认配置

| 配置 | 默认值 | 说明 |
| --- | --- | --- |
| `SegmentSize` | 4 MiB | 每段物理容量 |
| `RollAt` | 0.90 | 越过该水位换段 |
| `PreallocAt` | 0.80 | 提前预分配后继段 |
| `RetainSegments` | 64 | 保留段数；负数表示不限制 |
| `RetainBytes` | 0 | 保留载荷字节上限；0 表示不限制 |
| `MaxExtraRatio` | 0.05 | 目标磁盘超额上限 |
| `PreallocRetries` | 12 | 预分配重试次数 |
| `PreallocRetryDelay` | 10 ms | 预分配重试间隔 |

## 边界

- 目录由单进程独占；第二个 `Open` 返回 `ErrLocked`。
- 回收策略会删除过期段，“零丢失”适用于仍在保留窗口内的已确认记录。
- `ReadAll` 使用打开时的段快照；并发追加可见于下一次读取。
- 预分配依赖 Linux `fallocate`；不支持的文件系统回退为零填充，功能一致但更慢。
