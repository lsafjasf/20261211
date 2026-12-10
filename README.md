# 20261211

分布式锁后端替换的参考实现：支持按命名空间逐个迁移，保证切换期零双持、零丢锁，
切换 ≤ 5 s，获取等待 p99 ≤ 100 ms，旧后端冻结保留 10 分钟且不再授予新锁。

## 快速开始

```bash
python3 demo.py                              # 端到端迁移演示
python3 -m unittest discover -s tests -v     # 17 个验证用例
```

## 目录

- `distlock/backend.py`：锁后端接口与线程安全内存实现（冻结、排空、TTL、fencing token）
- `distlock/phases.py`：`OLD -> PREPARE -> MIGRATING -> NEW` 阶段状态机与 CAS 阶段存储
- `distlock/manager.py`：按阶段路由的锁管理器，处理阻塞等待、冻结竞态与延迟埋点
- `distlock/coordinator.py`：冻结-排空-翻转编排、超时回滚、10 分钟保留期与 reaper
- `distlock/audit.py`：双持安全审计器
- `tests/`：互斥压力、切换 SLO、p99 延迟、保留期、回滚与命名空间隔离测试
- `docs/migration-design.md`：协议、安全性论证、失败模式与运维步骤

核心协议：旧后端先冻结并排空到零存活租约，再翻转到新后端；切换请求在路由层等待，
从结构上保证同一资源任意时刻只可能在一个后端上持有。
