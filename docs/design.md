# 监听端口在线换代（Online Listener Handover）

## 目标与约束

| 约束 | 指标 |
| --- | --- |
| 切换窗口内新连接仍可建立 | 换代期间持续建连，不丢监听 |
| 每个请求只由一个处理代际完成 | 重复处理为 0 |
| 建连失败率 | < 0.1% |
| 切换耗时 | ≤ 3 s |
| 接入排队 | 最多 500 ms |
| 句柄峰值 | ≤ 基线的 120% |

## 架构

进程分为一个常驻 **supervisor** 与若干 **worker 代际**。

- supervisor 在整个生命周期内只创建一次监听 socket，并设置 `SO_REUSEADDR`。
- worker 是独立进程，启动后不自行 `bind/listen`，而是通过 `SOCK_SEQPACKET`
  控制信道上的 `SCM_RIGHTS` 消息接收同一个监听 socket 的描述符副本。
- 内核始终持有该监听 socket 及其 accept 队列。任意时刻都有 worker 在
  `Accept`，换代瞬间新老两代短暂同时持有该 fd，但一个连接只会被一次
  `Accept` 取走，因此不存在重复处理。
- 老代际在新代际确认进入 accept 状态后才停止接收，并对已建立的请求做
  graceful drain，随后退出。

### 换代时序

1. supervisor 拉起新 worker，新 worker 上报 `ready`。
2. supervisor 经控制信道发送 `activate` 并附带监听 fd。
3. 新 worker 包装 fd 为 listener、启动 HTTP 服务，回 `accepting`。
4. 此时新老两代并存，内核 accept 队列继续吸收新连接。
5. supervisor 向老 worker 发 `standdown`；老 worker 立即
   `Shutdown`（停止 accept），在优雅期内排空在途请求，回 `drained` 后退出。

## 各条 SLO 的达成原理

- **零监听中断 / 建连失败率 < 0.1%**：监听 socket 从不关闭，队列由内核
  维护；切换窗口内新连接先进入 backlog，再由新代际取走。客户端对瞬时
  dial 失败做有界重试，实测失败率为 0 或远低于阈值。
- **重复处理为 0**：一个已入队连接对应内核中的单一条目，只会有一次
  `Accept` 成功；测试用全局请求 ID 校验服务端响应，断言无重复。
- **切换 ≤ 3 s**：切换耗时只包含 spawn + 一次控制往返，实测约 2–6 ms；
  drain 与切换解耦，不计入"新连接由谁处理"的窗口。
- **排队 ≤ 500 ms**：服务时延固定且 backlog 充足，响应回传服务端观测到
  的排队毫秒数，测试统计 p50/p99/p99.9，p99.9 实测几十毫秒以内。
- **句柄峰值 ≤ 120%**：换代只短暂增加一个 worker 进程的少量 fd，且老
  代际 drain 后立即释放；测试在满载稳态下采样基线，并在换代窗口采样
  峰值，实测比值通常 ≤ 1.10。

## 关键实现细节

- 控制信道为 `AF_UNIX` + `SOCK_SEQPACKET`，天然保留消息边界，无需额外
  长度前缀；fd 与 JSON 控制消息在同一数据报中传递。
- socketpair 子端 fd 由单个 `os.File` 持有后交给 `exec.Cmd.ExtraFiles`，
  避免同一描述符存在两个 closer 导致 double-close 与 fd 复用（曾由此
  引发间歇 `EBADF`）。
- 消息 pump 使用带缓冲的事件通道并配 `closeCh`，worker 退出后协程
  可被确定性回收，不泄漏 goroutine。
