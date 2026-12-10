# bitmapfont：带一致模式校验的点阵字形表

纯 Go 标准库实现。面向不可信的 1bpp 点阵字形数据，在暴露任何字形位图前
校验字形索引顺序、行宽（stride）和行尾填充位。合法字体逐位还原；非法索引
和跨字形越界读取均被稳定拒绝。

## 线格式

魔数为 `BGF\x01`，整数使用大端序：

```text
file   := magic[4] flags:u8 reserved[3] count:u32 glyph*
glyph  := index:u32 width:u16 height:u16 stride:u16 reserved:u16 bitmap
bitmap := stride * height bytes
```

- `flags` 必须为 0：MSB-first、每像素 1 bit。
- 头部和字形记录中的保留字节必须为 0。
- `index` 必须严格递增且唯一，允许稀疏索引（例如字符码）。
- `width`、`height` 必须非零且不超过预算。
- `stride` 必须恰好等于 `ceil(width/8)`，不能借用相邻字形的行宽。
- 每行最后一个字节中宽度之后的填充位必须为 0。
- 每条记录恰好消费 `stride*height` 字节，下一条记录从该边界开始。

这三项约束消除歧义：索引一致决定查询结果，行宽一致决定记录边界，填充位
一致保证像素不会串到下一行或下一个字形。

## API

```go
font, err := bitmapfont.Parse(data) // 零拷贝，data 在字体使用期间必须只读
if err != nil {
	var classified *bitmapfont.Error
	if errors.As(err, &classified) {
		// classified.Code、Offset、Glyph 可稳定分类。
	}
}

glyph, err := font.Glyph(0x41) // 二分查找；缺失索引匹配 ErrInvalidIndex
if err == nil {
	pixel := glyph.Bit(x, y) // 越界访问返回 false，不会 panic
	row, ok := glyph.Row(y)  // 只读的 packed 行视图
	packed := glyph.Bitmap() // 独立副本，填充位已保证为零
}
```

编码器不自动重排来源，要求调用方按严格递增索引提供字形。它会清零调用方
传入的填充位，写出唯一规范形式：

```go
defs := []bitmapfont.GlyphDef{
	{Index: 0x41, Width: 8, Height: 8, Bits: make([]byte, 8)},
}
data, err := bitmapfont.Encode(defs)
```

## 稳定错误分类

| `Code` | 含义 |
| --- | --- |
| `truncated` | 头部、记录头或声明位图不完整 |
| `bad_magic` | 魔数不匹配 |
| `bad_flags` / `bad_reserved` | 非规范位或保留字节非零 |
| `index_order` | 索引重复或非严格递增 |
| `bad_width` / `bad_height` | 尺寸为零或超过预算 |
| `row_mismatch` | `stride != ceil(width/8)` |
| `padding_nonzero` | 行尾填充位非零 |
| `input_limit` / `memory_limit` | 输入或输入加元数据超过预算 |
| `glyph_limit` | 声明字形数超过预算 |
| `trailing_bytes` | 最后一条记录后仍有字节 |
| `invalid_index` | 查询索引不存在，可用 `errors.Is(err, ErrInvalidIndex)` |

## 预算与内存

`DefaultLimits()`：

| 预算 | 默认值 |
| --- | --- |
| 输入大小 | 32 MiB |
| 输入加字形元数据 | 48 MiB |
| 硬内存上限 | 64 MiB |
| 最大字形数 | 1,000,000 |
| 最大宽、高 | 16,384 |

解析器在 `make([]Glyph, count)` 之前先校验元素数、元数据预算和输入预算；
合法位图只保存输入切片上的只读视图，不复制像素数据。

## 验收

```sh
go test ./... -count=1
go test -race ./... -count=1
go test . -fuzz=FuzzParse -fuzztime=10s
go run ./cmd/glyphbench -output artifacts/acceptance-report.json
```

默认验收语料约 8 MiB、55,000 个混合宽高字形。验收器检查：

- 合法还原：逐字形比较 packed 位图、尺寸和全部行填充位，还原率必须 100%。
- 非法索引：扫描首索引之前的索引、索引空洞、末索引之后的 1,024 个索引和
  `MaxUint32`，拒绝率必须 100%。
- 跨字形串位：检查每个字形的行边界和填充位；另用 8 个畸形样本覆盖填充位、
  stride、重复索引、记录错位、插入/删除字节、截断和单个像素修改隔离。
  串位违规数必须为 0。
- 加载：完整解析上述字体，中位数必须不超过 2 秒。
- 内存：读取 Linux `VmHWM`，进程峰值 RSS 必须不超过 64 MiB。
- 吞吐：同一进程、同一输入，对比“只检查边界并复制位图”的旧加载器；5 轮
  中位数的新路径吞吐不得低于旧路径的 92%（即最多下降 8%）。

最近一次本机报告见 `artifacts/acceptance-report.json`。实测约为：

```text
合法还原        55,526 / 55,526   (100%)
非法索引拒绝    167,548 / 167,548 (100%)
跨字形违规      0
加载            2.3 ms   (上限 2 s)
峰值 RSS        46.4 MiB (上限 64 MiB)
吞吐保留率      171.5%   (下限 92%)
```

具体数字依赖 CPU、Go 版本和系统负载；验收命令会在本机重新测量并判定。

## 代码结构

- `format.go`：魔数、预算、稳定错误码与位掩码计算。
- `parse.go`：单趟解析、分配前预算检查、索引/行宽/填充位校验。
- `glyph.go`：二分索引查询、只读行视图、安全位访问。
- `encode.go`：规范编码与输出缓冲预检。
- `parse_test.go`、`fuzz_test.go`：边界、拒绝路径与模糊测试。
- `benchmark_test.go`：新解析器与旧加载器基准。
- `internal/baseline/`：仅供吞吐对比的边界检查基线。
- `internal/corpus/`：确定性合法语料和规范位图辅助。
- `cmd/glyphbench/`：还原率、拒绝率、串位、加载、RSS 和吞吐验收器。
