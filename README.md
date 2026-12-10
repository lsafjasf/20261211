# LSM 启动孤儿文件区分与安全回收

`lsmorphan` 是一个仅依赖 Go 标准库的 LSM 启动期孤儿文件识别/回收参考实现。
启动扫描把目录项分为**活跃文件、失败上传半成品、历史保留文件**，并对证据不足的
路径采用保守挂起策略；只有通过权威清单和第二道保护校验的文件才会进入删除计划。

完整设计见 [DESIGN.md](DESIGN.md)，机器可读验收证据见
[`artifacts/orphan-acceptance-report.json`](artifacts/orphan-acceptance-report.json)。

## 分类语义

| 类别 | 判定证据 | 启动后动作 |
| --- | --- | --- |
| `active` | `CURRENT -> MANIFEST` 中的活动 SST/WAL/元数据；`CURRENT`、`LOCK`、`MANIFEST-*`、`OPTIONS-*` 命名保护 | 永不删除，回收后逐项 `Lstat` 审计 |
| `failed_upload` | 上传日志终态 `failed/aborted/canceled`；或过期 `uploading` 心跳；或 `upload-staging/` 下老化的 `.part/.tmp/.stage/.uploading` | 写入 JSONL 计划，并发安全删除 |
| `history_retained` | `history/retention.json` 中 `retain_until >= now` | 保留；回收后审计仍存在 |
| `history_expired` | 保留策略 `retain_until < now` | 作为可回收历史文件进入计划 |
| `upload_in_progress` | 未超时的上传日志，或 30 秒宽限期内的新临时文件 | 视为可能仍有写入者，保护 |
| `unknown_hold` | 无清单引用的 SST、未登记历史目录文件、符号链接、策略索引等 | 只报告不删除，等待人工/清单恢复 |
| `internal_state` | `.orphan-state/` 扫描计划目录 | 扫描时跳过，避免自引用 |

核心安全原则是：**删除资格采用白名单证据，而不是“不在清单中就删除”**。
即使计划文件被篡改，回收器仍会再次检查类别、活动/保留保护集、根目录 containment、
文件大小和 Linux inode。

## 快速验证

```sh
go test ./... -count=1
go test -race ./... -count=1
go vet ./...
go test -bench=BenchmarkStreamingScan -benchtime=20x -run '^$' ./...
```

端到端 SLO 验收：

```sh
go run ./cmd/orphan-acceptance --output artifacts/orphan-acceptance-report.json
```

默认场景生成 4,312 个目录项，其中 2,600 个可回收文件、逻辑大小
`2,726,297,600` 字节（约 2.54 GiB）。本次容器内实测：

| SLO | 目标 | 默认场景实测 |
| --- | --- | --- |
| 活跃文件误删 | `0` | `0`；回收后活动引用和未来保留文件全部存在 |
| 90% 可回收空间释放 | 5 分钟内 | 最终释放 100%，到达 90% 检查点 4.90 ms |
| 启动扫描 | `<= 20 s` | 6.68 ms（页缓存、稀疏夹具） |
| 额外扫描 I/O | `<= 10%` | 逻辑 I/O 当量比率 `1.0326` |
| RSS | `<= 256 MiB` | 采样峰值 `11.07 MiB` |
| 回收失败/保护拒绝 | `0` | `0` |

更大的压力场景使用 19,524 个文件、13,000 个可回收文件和约 12.7 GiB 逻辑稀疏数据：
扫描约 31 ms，90% 检查点约 18 ms，I/O 比率 `1.0341`，RSS 峰值约 `16.17 MiB`。
这些数字证明算法和内存边界；生产磁盘上的绝对耗时应使用真实数据和
`--file-bytes`/并发参数重新验收。

## 库用法

```go
ctx := context.Background()
cfg := orphan.DefaultConfig("/var/lib/lsm/db")
cfg.Now = time.Now()

startup, err := orphan.OpenStartup(ctx, cfg)
if err != nil {
    return err
}
log.Printf("scan classes: %+v", startup.Report.FilesByClass)

reclaim, err := startup.Reclaim(ctx) // 内部使用 cfg.ReclaimTimeout，默认 5m
if err != nil {
    return err
}
if !reclaim.ThresholdReached || reclaim.ReleaseRatio < cfg.Threshold {
    return fmt.Errorf("reclaim SLO not met: %+v", reclaim)
}
```

扫描过程不保存完整路径切片：候选条目以 JSONL 流式写入
`<root>/.orphan-state/orphan-plan-*.jsonl`，聚合器只保留计数、字节数和每类
有界样本。回收器以固定 worker 池和有界 channel 读取计划。

## 自定义验收场景

```sh
go run ./cmd/orphan-acceptance \
  --root /tmp/lsm-orphan-scenario \
  --keep \
  --active 2000 --failed 4000 --retained 800 --expired 2000 \
  --unknown 200 --recent 8 \
  --file-bytes 1048576 \
  --workers 16 \
  --startup-timeout 20s \
  --reclaim-timeout 5m \
  --output artifacts/custom-report.json
```

退出码 `0` 表示所有门禁通过；`1` 表示 SLO/分类门禁失败；`2` 表示夹具、
扫描或报告写入等运行错误。

## 代码结构

- `types.go`：配置、分类、扫描报告、回收报告和启动句柄。
- `references.go`：加载 `CURRENT`、manifest、保留索引和上传日志。
- `classifier.go`：保守分类规则与时间边界。
- `scanner.go` / `aggregate.go`：并行背压扫描和有界聚合。
- `plan.go`：流式 JSONL 删除计划。
- `reclaimer.go`：二次安全校验、并发删除和 90% 计时。
- `metrics.go`：逻辑 I/O 计数与 `/proc/self/status` RSS 采样。
- `lock.go` / `lock_linux.go`：`LOCK` 排他咨询锁。
- `fixture.go` / `acceptance.go` / `slo.go`：确定性场景、SLO 门禁和安全审计。
- `cmd/orphan-acceptance/`：命令行验收入口。
- `*_test.go`：分类边界、安全拒绝、幂等回收和端到端 SLO 回归。
