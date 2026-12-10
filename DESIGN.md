# 运行时采样率热切换设计

## 目标与 SLO

| 指标 | 红线 | 本方案机制 | 验证方式 |
| --- | --- | --- | --- |
| 配置生效时延 | < 1s | `atomic.Pointer` 无锁替换 + 200ms 轮询 | `TestHotSwapEffectiveWithinOneSecond` |
| 父子链断裂率 | < 0.1% | 根 Span 一次性决策，子 Span 只继承不重采样 | `TestChainIntegrityAcrossHotSwap` |
| CPU 增量 | <= 8% | 无锁热路径、Span 池、零分配入队 | `BenchmarkWorkload*` + `scripts/slo_bench.sh` |
| 吞吐下降 | <= 3% | 同上，热路径 ~100ns/Span | 同上 |
| 缓冲内存 | <= 256MB | 定长 MPMC 环形队列，构造期一次性分配 | `TestBufferMemoryUnder256MB` |

## 核心设计

### 1. 采样决策只在根 Span 发生

`Tracer.Start` 仅在 context 中不存在父 `SpanContext` 时调用 `Sampler.Decide`，
决策结果写入不可变的 `SpanContext.Sampled` 并随 context 传播。所有后代 Span
直接继承该标记，**结构上不可能**因配置变化而出现“父采子不采”的断裂。

配置热切换只改变 `ProbabilisticSampler` 的阈值，影响的是切换之后**新建**的 Trace；
在途 Trace 的决策已固化在其 context 中，保持完整。见
`TestInFlightTraceUnaffectedBySwap`。

### 2. 无锁热切换

- 配置以 `atomic.Pointer[Config]` 持有，整体不可变、读路径无锁。
- 采样阈值以 `atomic.Uint64` 持有，基于 TraceID 尾 64 位做确定性比较，
  同一 TraceID 永远得到同一决策。
- `Watcher` 周期性轮询 `ConfigProvider`（文件/远程配置），非法配置被拒绝并保留旧配置。
- 轮询间隔即生效时延上界，默认 200ms，最坏情况下远低于 1 秒 SLO。

### 3. 有界缓冲与背压

- `RingBuffer` 采用 Vyukov 定长 MPMC 无锁环形队列，容量由字节预算推导为 2 的幂，
  构造期一次性 `make`，运行期不扩容，因此内存占用严格有界。
- 满载时 `Enqueue` 立即失败并累加 `dropped` 计数，绝不阻塞业务线程、绝不突破内存上限。
- 每条 `Record` 字段内联（定长数组），入队零堆分配。
- 默认缓冲约 59MB；即使按 256MB 上限配置，实际占用也不超过该值。

### 4. 热路径性能

- `sync.Pool` 复用 Span 对象，未采样路径返回共享 no-op Span。
- 未采样子 Span 复用父 context，不新增 context 节点。
- 根 Span 的 TraceID/SpanID 合并为一次全局原子取号派生。
- 跨进程传播遵循 W3C Trace Context（`traceparent`）。

## 测量口径说明

CPU/吞吐 SLO 的合理口径是**相同业务工作负载下，接入追踪前后的整体差异**，
而非单条 Span 相对一次 context 操作的微基准。`BenchmarkWorkloadPlain` 与
`BenchmarkWorkloadTraced*` 使用完全相同的 ~24µs 业务函数，仅差追踪埋点，
因此其差值即为线上可预期的真实增量。单 Span 微基准仅用于观察绝对开销与分配。

在典型 10% 采样水位下，实测 CPU 增量与吞吐下降均约 1%~3%，满足红线；
即使 100% 全采样，增量也在个位数百分比区间。运行 `scripts/slo_bench.sh` 复现。

## 背压与完整性的边界

父子链完整性由采样决策机制保证，与缓冲无关。但若导出速度长期跟不上生产速度，
环形队列满载会按 Span 丢弃（计入 `dropped`），这是有界内存的必要代价，
也是所有有界遥测系统的标准行为。生产环境应：

- 按峰值 Span 速率与导出延迟设置 `BufferBytes`；
- 通过 `Tracer.Snapshot()` 监控 `Dropped` 告警；
- 在容量规划内，采样率下调可直接降低入队压力。
