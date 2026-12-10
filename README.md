# KVID

KVID 是固定 16 字节、跨平台字节序稳定的键值标识。它把字节序组、时间字段
版本和保留位放在同一个布局字节中，并用反码校验字节消除布局歧义。

## 规范布局

```text
offset  size  field
0       2     "KV" magic
2       1     layout
3       1     layout ^ 0xff
4       8     time, 48-bit payload, high 16 bits must be zero
12      2     sequence
14      2     node
```

`layout` 的位定义：

```text
bits 7..6  byte-order group
  00       canonical, big-endian payload
  01       legacy little-endian payload
  10       legacy big-endian payload
  11       rejected
bits 5..3  time-field version
  001      v1, seconds since Unix epoch
  010      v2, milliseconds since Unix epoch
  others   rejected
bits 2..0  reserved, must be zero
```

只有 `(group, version, reserved) = (00, 001, 000)` 和
`(00, 010, 000)` 是规范布局。规范编码始终把 `time/sequence/node` 写成
大端序，因此同一逻辑标识在 amd64、arm64、s390x 等主机上产生相同字节。
拒绝规则包括：magic 错误、布局反码不匹配、保留位非零、未知组、未知版本、
时间字段越界。

测试向量：

```text
time      = 0x0123456789ab
sequence  = 0xbeef
node      = 0x1234
version   = 2
canonical = 4b5610ef00000123456789abbeef1234
```

## 迁移

`Canonicalize` 接受简单迁移所需的六个合法布局组合并输出唯一规范形式。
已经规范的记录会逐字节复制，不会因版本或主机变化而改写。再次迁移同一
结果仍是相同字节，即迁移幂等；错误布局在写入前被拒绝。

```go
id := kvid.ID{
    Time:     0x0123456789ab,
    Sequence: 0xbeef,
    Node:     0x1234,
    Version:  kvid.Version2,
}
record, _ := id.Encode()

normalized := append([]byte(nil), record[:]...)
_ = kvid.Canonicalize(normalized, normalized)
// normalized == record[:]
```

`EncodeLegacy` 仅用于生成兼容性测试数据。新写入路径应使用 `Encode`。

## 批量与内存

- `CanonicalizeInPlace` 和 `ConvertBatch` 不分配堆内存，逐条记录验证并迁移。
- `ConvertReader` 使用单个固定缓冲区，默认 64 KiB，允许上限 64 MiB。
- 遇到首条坏记录即停止；此前记录可能已经完成规范化。
- 同一批数据不会保留完整输入和输出副本，内存占用由调用方的缓冲区决定。

## 命令行

```bash
go run ./cmd/kvid encode 2000000000000 48879 4660
go run ./cmd/kvid decode 4b5610ef00000123456789abbeef1234
go run ./cmd/kvid check 4b5610ef00000123456789abbeef1234
go run ./cmd/kvid migrate 4b5650afab89674523010000efbe3412
go run ./cmd/kvid bench
```

## 验证

```bash
go test ./...
go vet ./...
go test -run '^$' -bench . -benchmem
go run ./cmd/kvid bench
```

`kvid bench` 默认使用 1,048,576 条记录（16 MiB），输入与输出合计
32 MiB，低于 64 MiB 工作集上限。它要求规范转换吞吐不低于迁移前路径的
92%，且额外转换开销不超过 8%。基线路径保留原有的字段解析与时间/版本
校验，但不包含新增的 magic、反码和规范布局校验。当前环境的一次结果：

```text
previous      11702251 ns/op  1367.3 MiB/s
canonical      4952596 ns/op  3230.6 MiB/s
stream         4620719 ns/op  3462.7 MiB/s
batch alloc            0 B/op
stream alloc       65584 B/op  (cap 67108864)
throughput       236.29% of baseline
overhead         -57.68%
working set   33620016 bytes  (cap 67108864)
PASS
```

同一命令在本机测得峰值 RSS 36.7 MiB，低于 64 MiB 上限。

基准数字依赖 CPU、Go 版本和调度状态；验收命令会在本机重新测量并检查
92% 与 64 MiB 两项门槛。
