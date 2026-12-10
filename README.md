# 插件代际热卸载运行时

零第三方依赖的 Python 标准库实现：插件按**代际（generation）**加载，轮换时先构造并初始化新代，
再原子切换路由指针；旧代停止准入后，按“取消后台回调 → 排空调用队列 → 插件收尾 → 关闭句柄 →
停止工作线程 → 释放代际引用”的顺序有界回收。

## SLO 达成

| 需求 | 实现机制 | 验收证据 |
| --- | --- | --- |
| 卸载后残留调用为 0 | 每代 `CallLedger` 跟踪 queued/running 票据；排空条件变量等待至 `active_count=0` | `artifacts/unload-slo-report.json` 中 `residual_calls=0` |
| 残留资源句柄为 0 | `HandleRegistry` 登记所有 `ctx.open_handle`；卸载时 `close_all()`，关闭后立即出账 | 报告 `residual_handles=0`；真实临时文件已关闭并删除 |
| 后台回调有界回收 | `CallbackRegistry` 管理周期回调和长驻线程；设置停止事件并按截止时间 join | `residual_background_tasks=0`、`residual_callback_executions=0`、`residual_managed_threads=0`；静默等待后计数不增长 |
| 内存回归 ≤ 64 MiB | 每代 16 MiB 压力缓冲，旧代引用显式释放并 GC；连续 20 次切换共分配/释放 320 MiB | 多轮运行 `memory_regression_mib < 0.2`，远低于 64 MiB |
| 切换 ≤ 8 秒 | 新代初始化成功后才切流；旧代清理使用同一 8 秒绝对截止时间；报告记录 activation/total | 默认场景 `max_switch_ms < 12`、`p95_switch_ms < 4` |
| 调用可排队 500 ms | 每代私有 FIFO 队列、worker 池、入队等待和队列截止预算；默认 `queue_timeout_seconds=0.5` | 实测排队等待约 90 ms；30 ms 预算的队列满场景会抛出 `CallQueueTimeoutError` |
| 一个请求不跨代际 | 请求票据、队列、worker、插件实例和台账全部属于单个 `Generation`；路由仅在未准入时重试最新代 | 2000+ 并发调用、8 次轮换中 `concurrent_generation_mismatches=0` |

以上数值来自本机重复运行 `python3 validate_slo.py`；每次运行都会刷新
`artifacts/unload-slo-report.json`。已完成 10 轮重复 `unittest`、6 轮重复 SLO 验收，
以及 100 代/800 MiB 累计分配的高强度运行；最终 7 个单元测试和 4 项 SLO 检查均通过。

## 快速运行

```bash
python3 -m unittest discover -s tests -v
python3 validate_slo.py
python3 validate_slo.py --cycles 40 --buffer-mib 32
```

验收脚本退出码为 `0` 表示全部检查通过；JSON 报告包含每项检查的通过状态、耗时和指标。

## 使用方式

```python
from plugin_runtime import PluginManager, RuntimeConfig
from examples.resourceful_plugin import ResourcefulPlugin

manager = PluginManager(RuntimeConfig())
manager.load("search", ResourcefulPlugin(buffer_mib=8))

result = manager.call("search", "ping")
print(result.generation_id, result.value)

switch = manager.reload("search", lambda: ResourcefulPlugin(buffer_mib=8))
print(switch.new_generation_id, switch.total_seconds)
print(switch.old_reclamation.residual_zero)

report = manager.unload("search")
print(report.residual_zero, report.open_handles_remaining)
manager.close()
```

`manager.call()` 返回 `CallResult`，其中带有 `call_id`、`generation_id`、排队耗时、执行耗时和插件返回值。
若只需要插件原始返回值，可使用 `result.value`。

## 插件契约

插件可继承 `plugin_runtime.BasePlugin`，实现：

- `initialize(context)`：分配资源并注册受管句柄/后台任务。
- `invoke(method, args, kwargs, context)`：处理请求；每个请求在当前代的私有 worker 中执行。
- `shutdown(context)`：所有在途调用和后台回调停止后执行最终业务收尾。

资源必须通过上下文登记：

```python
handle = context.open_handle("index-file", file_object)
task = context.start_background("refresh", callback, interval=1.0)
context.start_background("worker", long_running_target)  # target(stop_event)
```

后台长任务应响应传入的 `threading.Event`，周期回调应使用可中断等待。运行时会取消并 join 这些线程；
插件自行创建且未登记的裸线程或文件描述符不在回收台账内。

## 模块结构

- `plugin_runtime/runtime.py`：`PluginManager`、插件槽位、路由指针和 reload/unload 编排。
- `plugin_runtime/generation.py`：代际状态机与有序回收流程。
- `plugin_runtime/calling.py`：调用票据、有界 FIFO 队列和每代 worker。
- `plugin_runtime/resources.py`：句柄台账、后台任务和回调注册表。
- `plugin_runtime/context.py`：插件上下文与 `BasePlugin`。
- `plugin_runtime/config.py`：500 ms、8 s、worker 和队列预算。
- `plugin_runtime/memory.py`：Linux RSS 采样与 GC/堆回收辅助。
- `examples/resourceful_plugin.py`：文件句柄、合成句柄、周期回调、长驻线程和内存压力插件。
- `tests/test_plugin_runtime.py`：生命周期、竞态、排队、代际隔离和 GC 测试。
- `validate_slo.py`：可重复的端到端 SLO 验收与 JSON 证据生成。

## 正确性边界

运行时对**协作式插件**提供确定性的台账归零和有界等待；若清理截止时间到达后仍有未结束调用或线程，
`unload()` 会返回非零残留报告并抛出 `UnloadTimeoutError`，不会伪装成回收成功。进程内 Python 无法安全
强杀阻塞在不可中断原生调用中的线程；需要对抗失控插件时，可在 `PluginManager` 外层为每代增加进程宿主，
由操作系统在 `SIGTERM/SIGKILL` 后回收线程和句柄。当前验收插件均在预算内协作退出。
