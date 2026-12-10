# TSB1 时间戳块格式

TSB1 把一段非空、非负的 int64 纳秒时间戳序列压缩成一个自校验的二进制块。
所有多字节整数均为无符号大端序；载荷内的 varint 使用小端 base-128 分组。

## 1. 块布局

```text
block   := header payload crc32
header  := magic:4 | features:1 | bucket_width:8 | count:4 | base:8   # 固定 25 字节
payload := record*                                                     # count-1 条
crc32   := uint32 大端，IEEE CRC32，覆盖 header+payload
```

`magic = "TSB1"`。`features` 必须同时置位显式符号位（bit0）和桶边界校验位
（bit1），即合法值固定为 `0x03`；其余位置位或任一必需位缺失都判 `bad_flags`。

`bucket_width` 取值域为 `[1, 1<<62]` 纳秒。`count` 至少为 1，且不超过配置的
`MaxCount`（硬上限 8,000,000）。`base` 是第一个时间戳，必须非负。

## 2. 记录编码

每条记录描述相对前一个时间戳的有符号差值，并独立记录桶下标跳转：

```text
record := signed(delta) signed(bucket_jump)
signed := sign:1 | magnitude:uvarint
```

- `sign` 为 `0`（正/零）或 `1`（负）；其它值判 `bad_sign`。
- 负号搭配零幅值是非法的负零，判 `bad_sign`。
- `magnitude` 是差值绝对值的 canonical uvarint。
- `bucket_jump = bucket_index(ts) - bucket_index(prev_ts)`，其中
  `bucket_index(ts) = floor(ts / bucket_width)`，本身也用显式符号编码。

解码器重建每个时间戳后，会独立计算桶下标并与记录的跳转比对，不一致判
`bucket_jump_mismatch`，从而覆盖跨桶跳变和伪造跳转。

## 3. Canonical varint

每个字节低 7 位承载数据，最高位表示还有后续分组。零值编码为单个 `0x00`。
零值上的冗余前导分组（如 `0x80 0x00`）判 `noncanonical_varint`；非零值
中间出现的零分组仍按标准 base-128 接受。第 10 个分组只允许承载 uint64 的
最高位，超过 int64 域的幅值判 `delta_overflow`。

## 4. 校验顺序与错误分类

1. 固定头不足 25 字节 → `truncated_header`。
2. magic → `bad_magic`；features → `bad_flags`；桶宽 → `bad_bucket_width`。
3. count 为 0 → `empty_sequence`；超过 MaxCount → `count_limit`。
4. base 为负 → `timestamp_out_of_range`；CRC 尾不足 4 字节 → `truncated_checksum`。
5. 逐条记录：符号、canonical varint、差值重建域、桶跳转；流提前结束判
   `truncated_tail`，单调模式遇到负差值判 `negative_delta`。
6. count 条记录消费完仍有剩余字节 → `trailing_bytes`。
7. CRC32 不匹配 → `checksum_mismatch`。

所有失败都返回包装 `ErrInvalidBlock` 的 `*Error`，携带稳定的 `Code`、
字节 `Offset` 和值 `Index`，且不会泄漏部分解码结果。

## 5. 资源边界

解码单块的主要工作集是 `count * 8` 字节的结果切片。硬内存上限
`HardMemoryBytes = 128 MiB`，200 万值结果约 16 MiB，单块恢复在亚秒级完成，
远低于 2 秒的服务级别目标。
