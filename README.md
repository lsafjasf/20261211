# 分级内存降载（Tiered Memory Load Shedding）

零依赖的 Python 实现（标准库即可运行），在内存高压时按压力等级分级降载，
并用可重复的模拟器验证全部 SLO。

## 需求与达成方式

| 需求 | 设计手段 | 验证位置 |
| --- | --- | --- |
| 关键请求成功率 ≥ 99.9% | 关键请求在所有等级准入概率恒为 1.0；准入前余量闸门通过收缩缓存为其腾内存，不拒绝关键流量 | `shedder.py` / `simulator.py` |
| RSS ≤ 512 MiB | 缓存硬字节预算 + 动态预算收缩 + 请求准入前 RSS 投影检查，分配前拒绝超额请求 | `cache.py` / `simulator.py` |
| 缓存命中率下降 ≤ 25% | 只淘汰冷数据；关键流量热键受保护；按等级渐进收缩（100% → 85% → 65% → 45%） | `cache.py` |
| 低优先级吞吐可降至基线 40% | `CRITICAL` 等级低优先级准入率 0.48（高于 40% 底线，为内存闸门预留余量） | `shedder.py` |
| 压力解除后 10 秒恢复 80% | 进入 `NORMAL` 后启动 10 秒冷却，准入率 2 秒线性爬满，80% 阈值在 1.6 秒达成 | `shedder.py` |

## 压力等级

监控器按 RSS 占 512 MiB 上限的比例分级，带迟滞阈值与连续 2 次确认，防止抖动：

- `NORMAL`：< 70%
- `ELEVATED`：≥ 70%（退出线 65%）
- `HIGH`：≥ 82%（退出线 77%）
- `CRITICAL`：≥ 90%（退出线 85%）

## 模块

- `load_shed/levels.py`：压力等级与请求优先级枚举、阈值默认值
- `load_shed/memory.py`：RSS 采样（Linux 读取 `/proc/self/statm`）与迟滞状态机
- `load_shed/cache.py`：字节硬上限 LRU 缓存，支持保护键、压力裁剪、动态预算
- `load_shed/shedder.py`：等级 × 优先级准入概率表与冷却恢复爬坡
- `load_shed/simulator.py`：确定性压力驱动、Zipf 热度流量、逐 tick 模拟引擎
- `load_shed/evaluate.py`：5 项 SLO 的逐条判定
- `run_demo.py`：端到端演示并打印 SLO 报告

## 运行

```bash
python3 run_demo.py
python3 -m unittest discover -s tests -v
```

演示输出包含各阶段（基线 / 压力 / 解除后 10 秒 / 完整恢复）的关键成功率、
缓存命中率、低优先级吞吐与峰值 RSS，以及 5 项 SLO 的 PASS/FAIL 判定。
模拟使用固定随机种子，修改 `SimulationEngine(seed=...)` 可做稳健性扫描。
