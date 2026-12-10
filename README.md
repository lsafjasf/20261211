# 队列所有权分批在线转交

本仓库交付旧代理下线时的队列所有权分批迁移设计与可执行验证：

- `DESIGN.md`：迁移协议、恰好一次语义、12 分钟/30 秒预算、灰度回滚和故障矩阵。
- `src/queue_handoff/`：确定性状态机、幂等账本、容量规划和百万记录仿真。
- `tests/test_handoff.py`：`unittest` 协议与规模门禁测试。
- `tools/handoff_gate.py`：运行百万场景并生成 `artifacts/handoff-report.json`。

运行验证：

```bash
python3 -m unittest discover -s tests -v
python3 tools/handoff_gate.py
```

当前默认仿真结果为 PASS：`1,000,000` 条记录全部产生唯一副作用，追平 `597.53s`，
最大切换窗口 `1.05s`，迁移 `1,168` 个未确认租约，丢失和重复副作用均为 0。
