# BMTX — 带联合校验的二进制矩阵容器

支持批量转置与并发解码的二进制位矩阵容器，对行跨距（row stride）、
转置标志（transpose flag）和尾部填充（tail padding）做联合校验。

## 容器格式（小端）

| 偏移 | 大小 | 字段 |
|---|---|---|
| 0 | 4 | magic `"BMX1"` |
| 4 | 1 | 版本（=1） |
| 5 | 1 | 标志位，bit0 = 转置存储 |
| 6 | 2 | 保留，必须为 0 |
| 8 | 4 | rows |
| 12 | 4 | cols |
| 16 | 4 | row_stride（每存储行字节数） |
| 20 | 4 | tail_pad（尾部填充字节数） |
| 24 | 4 | header_crc（字节 [0,24) 的 CRC32） |
| 28 | 4 | data_crc（数据区 CRC32） |
| 32 | .. | 数据区：stored_rows × row_stride 字节 |
| .. | .. | 尾部填充：tail_pad 个 0 字节 |

`stored_rows = 转置 ? cols : rows`，最小跨距为 `ceil(每行存储位数 / 8)`。

## 联合校验规则

- 跨距仅满足相反朝向 → `LAYOUT_CONFLICT`（而非通用跨距错误）
- 缓冲区长度恰好等于相反朝向的布局 → `LAYOUT_CONFLICT`
- 数据校验失败但按相反朝向重算校验通过 → `LAYOUT_CONFLICT`
- 跨距对两种朝向都不够 → `STRIDE_TOO_SMALL`
- 尾部填充非零 → `PADDING_NONZERO`；长度不符 → `SIZE_MISMATCH`

## 构建与验证

```sh
make test   # 还原率 / 冲突识别 / 错误分类 / 故障隔离
make bench  # 吞吐损耗、并发批处理、内存上限
```

## 指标（本机实测）

- 合法矩阵还原率：100%（3000/3000）
- 布局冲突识别率：100%（3000/3000）
- 错误分类准确率：100%（20000/20000，要求 ≥ 99.9%）
- 校验带来的转换吞吐损耗：约 2%（上限 12%）
- 峰值内存：约 30 MB（上限 256 MB）
- 故障隔离：异常矩阵仅影响自身结果槽，不影响同批与下一批

## API 摘要

- `bmtx_encode` / `bmtx_decode`：编码、校验并解码为紧凑行主序位矩阵
- `bmtx_validate`：仅做联合校验
- `bmtx_decode_unchecked`：受信数据的无校验快速路径（吞吐基线）
- `bmtx_batch_decode` / `bmtx_batch_transpose`：线程池并发批处理，
  逐项故障隔离
