# SLS/1 字符串列表流规范

状态：规范性文档。所有多字节整数均为无符号大端序。

## 1. 帧格式

```text
帧   := magic:4 | body_len:u32 | body:body_len 字节 | sentinel:4
body := item*
item := len:u32 | payload:len 字节
```

```text
magic     = 53 4c 53 31          ("SLS1")
sentinel  = ff ff ff ff          (4,294,967,295)
```

`body_len` 只计算 `body`，即所有 `len + payload` 之和，不包含 `magic`、
`body_len` 字段本身和尾部 `sentinel`。

空列表合法：`body_len = 0`，帧中立即出现 `sentinel`。
空字符串合法：`len = 0`，`payload` 为空。
字符串内容不转义，可以包含 `magic` 或 `sentinel` 的字节序列；解析始终由
长度字段驱动，不做字节模式切分。

## 2. 上限

```text
MaxItemBytes = 4 MiB      = 4,194,304
MaxBodyBytes = 32 MiB     = 33,554,432
MaxItems     = 1,048,576
```

`sentinel` 大于 `MaxItemBytes`，因此合法条目长度与终止哨兵永远不冲突。
编码器拒绝超限输入。解码器在分配或缓冲之前检查上限。

内存模型：解码器不缓存完整列表。跨块条目最多缓存 `MaxItemBytes`，跨块
固定字段最多保留 3 字节，损坏 body 使用常量空间流式跳过。单个列表即使
达到 `MaxBodyBytes`，也不需要等长内存。

## 3. 合法帧验证顺序

解码器按以下顺序验证：

1. 帧起点必须是 `magic`。
2. `body_len <= MaxBodyBytes`。
3. body 内每个 `len <= MaxItemBytes`，且 `4 + len` 不超过 body 剩余长度。
4. 条目数量不超过 `MaxItems`。
5. item 边界必须恰好到达 `body_len`。
6. body 结束后必须有完整 `sentinel`。
7. 哨兵之后只能出现下一个 `magic`、EOF，或由错误分类处理的重复哨兵。

任一条失败时，该列表通过 `EventListEnd.Err` 报告，不能作为合法列表输出。

## 4. 错误分类

### missing_terminator

body 已完整读取，但在应有 `sentinel` 的位置：

* 遇到 EOF；或
* 遇到下一个 `magic`（说明下一帧已开始）。

若遇到下一个 `magic`，解码器不消费该 `magic`，而是回放为下一帧起点。
这与“body 未读完就 EOF”的 `truncated_tail` 明确不同。

### duplicate_terminator

合法 `sentinel` 之后、下一帧 `magic` 之前，出现一个或多个完整 `sentinel`。
这些多余哨兵属于前一个错误列表；跳过它们后继续解析下一帧。

### truncated_tail

流在下列任一结构完成之前结束：

* 部分 `magic`；
* 部分 `body_len`；
* body 少于声明的 `body_len`；
* 部分 `len`；
* 部分 payload；
* 部分 `sentinel`。

完整 body 之后完全没有哨兵字节属于 `missing_terminator`；只有部分哨兵
字节时属于 `truncated_tail`。

### 其他错误

```text
bad_magic       帧起点不是 magic
list_too_large  body_len 超过 MaxBodyBytes
item_too_large  item len 超过 MaxItemBytes
too_many_items  条目数超过 MaxItems
body_mismatch   item 框架与 body_len 不一致
```

## 5. 恢复与不吞下一列表

恢复遵循“先结束当前错误列表，再从其帧边界继续”：

* `missing_terminator`：body 完整，下一帧 `magic` 回放，下一列表正常输出。
* `duplicate_terminator`：跳过多余哨兵，下一帧 `magic` 正常解析。
* 声明 body 未完成但 item 边界出现下一帧 `magic`：当前列表报
  `truncated_tail`，`magic` 回放。
* `body_len` 与 item 长度不一致：按 `body_len` 精确跳过剩余 body，再检查
  哨兵；下一帧边界不被该错误 body 占用。
* `bad_magic`：保留末尾最多 3 字节用于跨块匹配，向后扫描下一个 `magic`。

因此，在帧元素边界可识别的错误之后，下一列表必须被还原。真正的 EOF
截断是流终止事件，之后不存在可恢复的列表。

## 6. 分块无关性

`Feed` 可以接收 1 字节到 4 MiB 的任意分块。事件序列、合法列表内容、
错误类型和列表序号只由所有分块拼接后的字节流决定，不由分块边界决定。
实现通过以下方式保证：

* 固定字段和 payload 在状态机中跨块续接；
* 跨块 payload 进入可复用条目缓冲；
* 完整且合法的帧走无状态迁移的快速路径；
* 未完整帧回落到同一状态机。

## 7. 参考向量

空列表：

```text
53 4c 53 31  00 00 00 00  ff ff ff ff
```

单条目 `"abc"`：

```text
53 4c 53 31
00 00 00 07
00 00 00 03  61 62 63
ff ff ff ff
```

两条目：空字符串、`"a"`：

```text
53 4c 53 31
00 00 00 09
00 00 00 00
00 00 00 01  61
ff ff ff ff
```
