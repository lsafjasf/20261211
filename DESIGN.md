# 可取消退役的 LSM 压缩设计

## 目标

压缩任务在任意非提交阶段都可取消。取消必须满足：

1. 活跃读取错误为零。
2. 5 秒内归还预算槽位、字节额度和输入表声明。
3. 不留下 `.stage`、未引用 `.sst` 或半写清单。
4. 不让被取消任务继续占用后续任务需要的预算。
5. 压缩吞吐下降不超过 15%。
6. 压缩后的持久化磁盘增长不超过 10%。

## 任务状态机

```text
pending -> running -> committing -> committed
               |           |
               v           v
           cancelled     failed
```

- `cancel()` 只允许在 `pending`/`running` 生效。若任务已进入 `committing`，
  取消返回 `False`，调用方可通过 `wait()` 获得真实结果，避免“已提交却报告取消”。
- 状态转换由引擎锁保护。取消和提交的竞争只有一个赢家。
- `retire(timeout)` 是 `cancel()` 加 `wait(timeout)` 的便捷组合。

## 三阶段发布

### 1. 暂存写入

`SSTWriter` 在目标目录创建隐藏文件：

```text
.<table-id>.stage
```

记录按 key 升序、sequence 降序归并。相同 key 只保留最大 sequence；墓碑仅在
bottommost 压缩中删除。写入器同时累计真实字节数，超过
`ceil(input_bytes * 1.10)` 立即失败。

### 2. 封存与取消检查

写完所有记录后执行：

1. 检查取消信号。
2. `flush + fsync` 暂存文件。
3. 再次检查取消信号。
4. 获取引擎锁并检查输入表仍属于当前版本。
5. 进入 `committing`，此后 `cancel()` 不能再获胜。

取消或任何异常发生在步骤 4 之前时，暂存文件被关闭并删除，清单不改变。

### 3. 原子发布

提交阶段执行：

1. `os.replace(stage, final.sst)`。
2. `fsync` 目录。
3. 以临时文件写新清单并 `fsync`。
4. `os.replace` 清单文件。
5. 在锁内切换不可变版本，再释放锁。

清单写入失败时删除刚重命名的输出，旧版本继续可用。启动时
`_remove_orphan_tables()` 清理任何遗留暂存文件和无清单引用的 SSTable。

## 读取隔离

每次读取先固定当前 `_Version`。版本内的 `SSTable` 不可变，读取期间不持有引擎锁。

删除不使用“版本 pin 数”，而是对每个物理文件做全局路径引用计数：

```text
_path_refs[path] = 所有已固定版本对该 path 的引用数
```

提交移除输入表时：

- 引用数为 0：立即删除。
- 引用数大于 0：加入 `_pending_deletes`，最后一个读者解除固定后删除。

这避免了“旧读者固定 v1，v2 无读者被提交退役，输入文件被提前删除”的竞态。
`audit_artifacts()` 不把仍被固定或在待删除集合中的文件视为半成品。

## 预算与后续任务

`ResourceBudget` 同时限制字节额度和任务槽位。任务在 worker 线程内申请租约：

- 申请使用 `Condition`，不存在忙等。
- 等待期间每 50 ms 检查取消信号，不会无限占用排队位置。
- 租约 `release()` 幂等，并在 worker `finally` 中调用。
- 输入表声明和固定版本也在同一清理路径归还。

因此压缩 A 被取消后，排队中的 B 不必等待 A 的完整生命周期，只需等待其安全的
回滚清理完成。`release_seconds` 从取消时间记录到租约和输入声明归还完毕。

## 吞吐控制

取消检查是单次布尔读取，默认每 256 条记录执行一次。该批大小可通过
`check_every` 配置。检查不获取锁、不做 I/O、不主动休眠。

`benchmarks/benchmark_compaction.py` 使用相同数据比较：

- 基线：事实上的无检查归并。
- 生产路径：每 32 条记录检查。

吞吐比定义为 `baseline_seconds / checked_seconds`，门禁要求 `>= 0.85`。

## 磁盘增长

每个压缩任务的输出上限由输入实际字节数决定：

```text
max_output_bytes = ceil(sum(input_sst.size_bytes) * 1.10)
```

超过上限时任务进入 `failed` 并回滚，不会提交膨胀输出。成功任务的
`output_bytes / input_bytes - 1` 是验收用磁盘增长率。

## 验收与测试

`AcceptanceInputs` 将五项指标集中门禁：

```python
AcceptanceInputs(
    active_read_errors=...,
    resource_release_seconds=...,
    half_product_residue=...,
    throughput_ratio=...,
    disk_growth_ratio=...,
)
```

测试覆盖：

- 压缩提交期间并发读取及旧版本淘汰。
- 写入中取消后清单不变、文件集合不变、残留为零。
- 单槽预算下取消任务向排队任务归还槽位。
- 旧版本长期固定时共享输入不会被提前删除。
- bottommost 墓碑产生空输出并原子移除输入。
- 清单重载后的 sequence 连续性。
- 15% 吞吐和 10% 磁盘增长边界。
