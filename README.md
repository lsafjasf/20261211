# SLS/1 流式字符串列表

本项目实现带“终止哨兵 + 长度上限”的字符串列表流。任意 1 字节到 4 MiB
分块产生相同结果；缺失终止、重复终止和截断尾分别报告；可恢复错误不会吞掉
下一列表。线格式见 `SPEC.md`。

## 使用

```go
// 编码：空字符串、包含哨兵字节的字符串都合法。
frame, err := sls.AppendStrings(nil, []string{"", "a\xff\xff\xff\xff"}, sls.Limits{})

// 流式解码：事件在 Feed/Finish 内同步交付。
dec := sls.NewDecoder(func(e sls.Event) error {
    switch e.Type {
    case sls.EventItem:
        use(e.List, e.ItemIndex, e.Item) // e.Item 仅在回调期间有效
    case sls.EventListEnd:
        if e.Err != sls.ErrNone {
            report(e.List, e.Err)
        }
    }
    return nil
}, sls.Limits{})
for _, chunk := range chunks {
    if err := dec.Feed(chunk); err != nil {
        return err
    }
}
if err := dec.Finish(); err != nil {
    return err
}
```

一次性接口：

```go
lists, problems := sls.DecodeAll(data, sls.Limits{})
// 只有通过校验的列表进入 lists；错误列表进入 problems。
```

`DecodeReader` 使用有界复用缓冲区，不保留完整输入。

## 错误分类

| 类型 | 判定 |
| --- | --- |
| `missing_terminator` | body 完整，但 EOF 或下一帧 `magic` 出现在哨兵位置 |
| `duplicate_terminator` | 首个哨兵后出现一个或多个完整哨兵 |
| `truncated_tail` | EOF 发生在 magic/长度/payload/body/部分哨兵中间 |
| `bad_magic` | 帧边界不是 `magic` |
| `list_too_large` | `body_len > 32 MiB` |
| `item_too_large` | 条目长度 > 4 MiB |
| `too_many_items` | 单列表超过 1,048,576 条 |
| `body_mismatch` | 条目框架未精确消耗 `body_len` |

缺失终止、重复终止、截断尾是三个独立类型。`missing_terminator` 遇到下一帧
`magic` 时会回放该帧；重复哨兵会被跳过；长度不一致的 body 按声明长度精确
跳过。因而下一合法列表仍会输出，且列表序号保持递增。

## 上限与内存

* 单条目 payload：4 MiB。
* 单列表 body：32 MiB。
* 单列表条目数：1,048,576。
* 解码器不缓存完整列表；跨块条目最多缓存一个 `MaxItemBytes`，跨块字段最多
  3 字节。32 MiB 单列表实测峰值约 15.4 MiB；106 MiB 多列表流实测峰值约
  0.55 MiB。

## 验证

```bash
go test ./...
SLS_PERF=1 go test -run TestThroughputBudget -v .
go run ./cmd/perfcheck
go test -run '^$' -fuzz FuzzChunkInvariance -fuzztime=10s .
```

测试覆盖：

* 合法列表在 1B–4 MiB 固定分块、每个单切点、随机分块下的逐字节还原；
* 合法帧的每一个截断长度，并区分 `missing_terminator` 与 `truncated_tail`；
* 缺失终止、重复终止、截断 body、body 长度不一致、坏 magic 后紧跟合法列表；
* 随机字节流和 fuzz 的全量/逐字节解码结果一致性；
* 32 MiB 单列表与 106 MiB 长流的峰值堆内存；
* 与同事件 API 的可信输入基线对比吞吐。

当前机器实测增量解码约 14–16 GB/s（64 KiB 分块），基线约 13–15 GB/s；
`TestThroughputBudget` 以 0.90 为下限，实测中位比值约 0.97–1.07。
`cmd/perfcheck` 低于 0.90 时以非零状态退出。

## 文件

* `spec.go`：线格式常量与上限。
* `decoder.go`：增量状态机、快速路径与恢复。
* `encoder.go`：帧编码。
* `decode_all.go`：一次性/Reader 便捷接口。
* `*_test.go`：分块、错误、fuzz、内存、吞吐验证。
* `cmd/perfcheck`：可复现的吞吐预算检查。
