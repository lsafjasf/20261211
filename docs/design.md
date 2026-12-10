# WAL 在线容量扩展设计

## 1. 目标

在持续成功返回的写入流上，允许 WAL 容量从 `C` 提升到 `C + D`，且不改变以下持久语义：

- I1：`Append` 成功返回后，记录已完整写入并 `fsync`。
- I2：任意两个成功序号之间没有缺口；恢复结果是连续持久前缀。
- I3：容量切换不复制、不重写任何已提交数据段。
- I4：容量清单的半写状态只能回退到旧容量或前进到新容量，不能制造不可读 WAL。
- I5：未提交或半写的记录不能通过 `ReadCommitted` 暴露。
- I6：扩容期间新写最多等待 500 ms；超时写不得被标记成功。
- I7：扩容临时空间不超过当前有效 WAL 数据量的 5%。

## 2. 组件

```text
Append goroutines
       |
       | capacity check + seq assign + frame append to queue (one mutex)
       v
  pending requests ---- batch (<= CommitBatchBytes) ----+
                                                        |
                                                   single writer
                                                   WriteAt frames
                                                   Sync segment(s)
                                                        |
                                                 durableSeq += batch
                                                        |
                                              wake all successful Appends

Expand caller -> expandMu -> write alternate CAPACITY slot -> fsync
                                     |
                                     +-> state lock: capacity += D; wake waiters

ReadCommitted -> snapshot durableSeq + segment ids -> scan seq <= watermark
```

只有一个写协程接触活动段文件，因此容量等待、组提交和段轮转不需要在磁盘 I/O
期间持有全局状态锁。多个调用方的 LSN 分配与入队在 `WAL.mu` 的同一临界区完成，
帧落盘顺序因此严格等于序号顺序。

## 3. 磁盘格式

所有多字节整数为小端，校验为 CRC32C（Castagnoli）。

### 3.1 清单 `CAPACITY`

固定 128 B，两个 64 B 槽：

| 偏移 | 内容 |
| --- | --- |
| 0 | magic `WLAFANM1` |
| 8 | version |
| 16 | generation |
| 24 | capacity bytes |
| 40 | slot CRC |

最高合法 generation 为准。扩容量总是写 generation 更大的另一个槽：

1. `WriteAt(slot, offset)` 写完整 64 B；
2. `fsync(CAPACITY)`；
3. 返回成功后，内存容量才生效。

若进程在步骤 1 或 2 中崩溃，旧槽仍完整，恢复选择旧 generation。文件本身常驻，
扩容不创建临时清单文件。

### 3.2 段 `wal-<id>.seg`

段头 32 B：magic、version、header length、segment id、header CRC。

记录 24 B + payload：

| 字段 | 大小 |
| --- | ---: |
| total length | 4 B |
| payload length | 4 B |
| sequence | 8 B |
| payload CRC32C | 4 B |
| header CRC32C | 4 B |

段尾 32 B：footer magic、data length、record count、CRC。写到该段最后一条记录
后，先写段尾并 `fsync`，再创建下一段。仅活动段允许没有段尾。

## 4. 提交顺序

一次 `Append`：

1. 在 `WAL.mu` 内检查 `admitted + frameLen <= capacity`；
2. 分配连续 sequence；
3. 编码带 payload/header CRC 的完整帧；
4. 将请求放入 FIFO，增加 `pending`；
5. 释放锁，等待该请求的完成通道。

写协程按 FIFO 取批，`WriteAt` 完整帧，然后对活动段 `Sync`。批内可能跨段：
已满段先写段尾并同步，再 `fsync` 新段头与目录项。只有所有涉及的段均同步后，
协程才把本批请求标成功、推进 `durableSeq` 并唤醒调用方。

新段在写入任何记录前已经完成：

1. 创建文件；
2. 写且 `fsync` 段头；
3. `fsync` WAL 目录，使文件名本身可恢复。

## 5. 在线扩容

`Expand(D)` 由 `expandMu` 串行执行：

1. 在状态锁下检查 WAL 未关闭、计算新容量并捕获当前 generation；
2. 释放状态锁；
3. 向另一个清单槽写入新 generation/capacity；
4. `fsync` 清单；
5. 重新取得状态锁，公开新容量，广播容量等待者。

已提交段不会被打开写、复制、rename 或删除。活动段也不预分配后续容量：追加时
文件按实际写入长度增长，所以不存在“扩容时先占一大块空盘”的临时空间。

当 `AutoExpand=true`，容量不足的 `Append` 只允许一个协程执行自动扩容，其余协程
继续等待容量通知。`AutoExpand=false` 时由外部扩缩容流程调用 `Expand`。两条路径
共享同一份清单协议。

容量等待有独立预算 `MaxQueueWait`。它只限制成功入队前的容量等待，不撤销已入队
写入；因此超时不会产生“返回失败但被当作已提交”的语义混淆。

## 6. 启动恢复

1. 读取 `CAPACITY` 最高合法槽；无合法槽时创建 generation 1。
2. 按段 id 升序扫描。
3. 若最后 32 B 是合法段尾且 `header + dataLen + footer` 与文件长度精确相等，
   按 sealed 段严格解析，任何 CRC/长度错误均为 `ErrCorrupt`。
4. 否则按活动段扫描；只允许最后一段在末尾出现一个不完整或 CRC 错误记录。
5. 所有完整记录的 sequence 必须从 1 连续递增。
6. 若存在可容忍尾部，将其截断到最后一个完整记录边界并 `fsync`。
7. 若恢复出的有效字节大于清单容量，把容量提升到至少 `validBytes` 并持久化。
8. 复用最后的活动段；若最后一段已封尾，则创建新活动段。

中段损坏不会被当作尾损坏忽略。封尾段的任何 CRC 错误都会使 `Open` 失败，而不是
静默跳过已确认记录。

## 7. 崩溃矩阵

| 崩溃点 | 恢复结果 |
| --- | --- |
| 帧已入队、尚未写盘 | 未确认，可丢失 |
| 帧已完整写盘、段尚未 `Sync` | 未确认；若设备保留则作为完整记录恢复 |
| 帧只写了一半 | 只可能位于活动段尾；截断 |
| 新段文件已创建、段头未同步 | 若文件头不完整，视为未确认空段；已确认记录都在旧段 |
| 段尾写一半 | 段按活动段扫描，完整记录保留，段尾半字节截断 |
| 清单新槽写一半 | 旧槽 generation 仍合法，回到旧容量；有效数据不受影响 |
| 清单 `fsync` 完成、尚未唤醒写者 | 重启读取新容量；最多提前恢复容量 |
| 批内部分段已封尾并同步、后续段未同步 | 已同步前缀可恢复；未确认批可全部缺失，不产生已确认序号缺口 |

最后一项依赖写入顺序：批内先完成旧段同步，再继续新段。若中途失败，调用方得到
错误，WAL 进入 fatal 状态，后续 `Append` 全部失败；不会在旧已确认前缀之后继续
接受新序号。

## 8. 可见性

`ReadCommitted` 开始时在状态锁下快照 `durableSeq` 和已登记段 id。扫描器：

- 只回调 `seq <= watermark`；
- 校验帧头、payload CRC 和连续序号；
- 遇到第一个 `seq > watermark` 即停止；
- 最后活动段允许文件尾半帧，因为其序号必然高于 watermark。

因此物理上完整但尚未 `fsync` 的帧不会出现在逻辑回放中。恢复后的
`durableSeq` 是最大连续完整记录序号。

## 9. 空间与指标

- `ValidDataBytes`：已提交记录帧字节，不含段头/段尾/清单。
- `TemporaryBytes`：扩容操作创建的临时文件或未使用预留字节。当前实现为 0。
- `MetadataBytes = PhysicalBytes - ValidDataBytes`：段头、段尾、清单等常驻元数据。
- `TemporaryRatio = TemporaryBytes / ValidDataBytes`，验收上限 5%。
- `MaxQueueWait`：从 `Append` 调用到写协程开始处理该请求的最长等待。
- `MaxExpansion`：单次 `Expand` 从开始到清单 `fsync` 完成的最长时间。

容量按记录帧字节限制，而段文件大小还包含少量常驻元数据。活动段惰性增长而不是
按 `SegmentBytes` 预分配，因此不会因大段阈值产生 5% 预算外空闲块。

## 10. 基准口径

`cmd/walbench` 对两种运行使用相同记录数、并发度、payload、段大小和组提交上限：

- baseline：容量足够大，不触发扩容；
- online expansion：初始容量 8 MiB，后台每 500 us 检查水位并调用
  `Expand(4 MiB)`；
- 两种运行结束后都用 `Crash` 模拟无段尾关闭，再 reopen 并逐条回放；
- 成功计数与恢复计数差为丢失；长度、writer token、iteration token 异常计为部分记录。

吞吐比定义为 `expansion records/s / baseline records/s`。报告中的门禁同时检查
零丢失、零部分记录、扩容 <= 10 s、排队 <= 500 ms、吞吐 >= 80% 和临时空间 <= 5%。

## 11. 边界

- 单进程单写协程，不含多进程 fencing。
- 不做 WAL 裁剪，因此容量只增不减；需要回收时应先由上层把稳定前缀归档，再实现
  按段回收，回收同样必须保持已确认前缀与目录同步语义。
- 对损坏仅提供“拒绝错误”与“尾截断”两类处理，不做跨副本修复。
- 底层存储必须遵守 `fsync` 契约；本实现不替代副本、校验或介质冗余。
