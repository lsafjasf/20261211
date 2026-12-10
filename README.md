# timerreconfig

面向大规模计时器的在线重配调度器。调度参数切换不遍历已有计时器，已有计时器保持句柄和取消状态，在新分辨率下按代际懒对齐执行。

## 能力

- `Parameters` 可在线切换分辨率、回调工作数和补触发策略。
- 重配采用原子参数交换，完成时间为微秒级。
- 取消状态写入条目元数据，重配、触发和周期重排都不会重新激活已取消计时器。
- 单次触发在堆中弹出后才进入 `StateFiring`，避免重复派发。
- 回调工作数通过可替换令牌池限制，切换期间允许短暂排队。
- 支持一次性、延迟、绝对时间和周期计时器。

## 使用

```go
options := timerreconfig.DefaultOptions()
options.Capacity = 1_000_000

scheduler, err := timerreconfig.New(options)
if err != nil {
    return err
}
defer scheduler.Close()

handle, err := scheduler.Schedule(timerreconfig.ScheduleSpec{
    At: time.Now().Add(time.Second),
}, func(event timerreconfig.Event) {
    // event.Generation == 2 after the reconfiguration below
    _ = event
})
if err != nil {
    return err
}

report, err := scheduler.Reconfigure(ctx, timerreconfig.Parameters{
    Resolution:  2 * time.Millisecond,
    WorkerCount: 48,
    CatchUp:     timerreconfig.CatchUpAlign,
})
if err != nil {
    return err
}

_ = handle
_ = report
```

## 验证

```bash
go test ./...
go test -race ./...
TIMERBENCH_ACCEPTANCE=1 go test -run TestMillionTimerAcceptance -v -timeout 45s
```

本机百万计时器验收结果：

- 建立 100 万计时器约 95 ms，重配约 3 µs。
- 99 万有效回调全部触发，漏触发 0、重复触发 0、取消后触发 0。
- 最大唤醒偏差约 3 ms，最大回调启动偏差约 3.4 ms。
- 进程 RSS 增量约 78–84 MiB，低于 96 MiB。

## 设计要点

`Scheduler` 只有一个唤醒循环。到期计时器由 `Core.PopDue` 在锁内原子地转为触发态，再交给受令牌池限制的回调 goroutine。

`Scheduler.Reconfigure` 只更新参数指针、代际和令牌池。`Core` 在 `NextDeadline` 和 `PopDue` 中按当前分辨率对原始 deadline 做 `alignUp`，因此不需要在切换时扫描百万条目。原始 deadline 保持不变，`Complete` 也按新参数安排下一次周期触发。

计时器元数据低 8 位保存状态，随后 32 位保存 occurrence。取消只改变状态位，堆中的陈旧索引会在弹出时跳过。
