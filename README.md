# genserver — 多进程滚动换代与信号所有权移交

主进程持有监听 socket，按“代”（generation）管理工作进程；任意时刻只有
一个代拥有外部信号的所有权，滚动换代时终止、暂停、重载只作用于目标代。

## 架构

- `genserver/master.py` — 主进程。维护权威路由表 `{代: [worker pid]}` 与
  单一 `owner_gen` 指针；换代状态机 `WAIT_READY -> DRAINING`：
  - `SIGHUP`：滚动换代。启动新一代，待其就绪后原子移交 `owner_gen`
    （handover），再优雅排空旧代（SIGTERM，超时兜底 SIGKILL）。
  - `SIGUSR1`：重载，仅转发给当前拥有信号的代。
  - `SIGTSTP` / `SIGCONT`：暂停 / 恢复，仅作用于当前拥有信号的代。
  - `SIGTERM` / `SIGINT`：优雅关停，排空当前代后退出。
- `genserver/worker.py` — 工作进程。继承监听 socket（新旧两代并存期间
  内核在两者间分发连接，因此切换无服务中断）；把收到的每个信号连同
  自己的代号写入日志，供验证误投递。
- `genserver/journal.py` — 多进程共享的 JSON Lines 事件日志
  （`O_APPEND` 单行原子写，`CLOCK_MONOTONIC` 时间戳可跨进程比较）。

信号按目标代的显式 pid 列表投递，且 handover 只是主进程主循环中的
一次指针交换，因此信号永远不会落到半退役的代上。

## 运行

```bash
python3 -m genserver.master --workers 2 --journal /tmp/j.jsonl --port-file /tmp/port
```

## 验证（验收指标）

```bash
python3 tests/test_rolling.py
```

100 轮滚动换代（期间注入重载与暂停/恢复信号），断言：

- 误终止 = 0（worker 收到 TERM 时其代必须已处于排空状态）
- 漏处理 = 0（每次信号转发都有对应代的处理记录；每次换代都完成）
- 单次切换 <= 2 s
- CPU 峰值 <= 1.5 核（采样 `/proc` jiffies）
- 服务中断 <= 100 ms（客户端持续请求，统计成功响应间的最大间隔）
