# 20261211

Repository initialized for 20261211.

## 事件循环优先级隔离

高优先交互任务与后台计算共享同一个 Node.js 事件循环时，本项目提供两套协作式调度器，
在不阻塞事件循环、不遗漏定时回调的前提下做优先级隔离。

### 结构

- `lib/scheduler.js`
  - `FifoScheduler`：单一 FIFO 队列，作为非隔离基线。
  - `IsolatedScheduler`：高/低优先双队列。每个 `setImmediate` 周期先服务至多
    `HIGH_QUOTA_PER_CYCLE`（默认 8）个高优先单元，再保证服务 1 个低优先单元。
    周期受 `sliceBudgetMs`（默认 4 ms）约束，随后让出事件循环。
- `lib/workload.js`：可移植的 CPU 忙等单元、自适应校准与确定性 PRNG。
- `lib/scenario.js`：两倍突发短请求、分片长任务、周期性定时器组成的负载场景。
- `bench/run-benchmark.js`：3 轮 FIFO/隔离配对基准与阈值断言。
- `test/`：调度契约与场景集成测试。

### 设计要点

- 所有 CPU 工作都拆成远小于时间片的协作单元，通过 `setImmediate` 让出，
  libuv 的 `setTimeout`/`setInterval` 回调可在同一事件循环中穿插触发。
- 低优先队列每周期至少获得一个服务槽，因此高优先任务持续到达时后台工作仍有
  确定的推进速率，不会无限饥饿；单个长任务的延后被服务速率严格上界约束。
- 单元异常经 `onError` 捕获并继续排空队列，不会中断调度循环。

### 运行

```bash
npm test          # 单元/集成测试
npm run bench     # 3 轮配对基准，结果写入 bench/results/priority-benchmark.json
```

可用环境变量微调基准：`BENCH_ROUNDS`（轮数）、`UNIT_MICROS`（单元目标耗时）。

### 验收阈值

- 两倍突发下短请求 p99 ≤ 80 ms。
- 后台饥饿次数为 0。
- 隔离模式总吞吐 ≥ FIFO 基线的 75%。
- 长任务首次分片延后 ≤ 30 s。
- 定时回调零漏执行、场景任务零异常。
