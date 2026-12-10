# boundednested：有界二进制嵌套数组

纯 Go 标准库实现，面向不可信二进制输入。解析器在读取或分配任何声明尺寸
之前，先校验元素宽度、声明元素数、乘法溢出、剩余输入、递归深度、节点数、
子槽位数和总内存预算。

## 线格式

版本魔数为 `BNA\x01`，随后是恰好一个根节点。所有整数使用大端序：

```text
file  := magic node
node  := width:u8 count:u64
leaf  := width in {1,2,4,8}
         payload = count 个 width 字节无符号整数
array := width == 0
         payload = count 个递归编码的 node
```

叶子节点不会复制 payload，而是保存输入切片上的只读视图；调用方在节点使用
期间不得修改输入。数组节点只有在子槽位预算通过后才分配。

## 有界契约

`DefaultLimits()`：

| 预算 | 默认值 |
| --- | --- |
| 输入大小 | 128 MiB |
| 输入 + 解析元数据 | 224 MiB |
| 硬内存上限 | 256 MiB |
| 最大深度 | 64 |
| 最大节点数 | 1,000,000 |
| 总子槽位数 | 4,000,000 |
| 总叶子元素数 | 32,000,000 |
| 总叶子字节数 | 128 MiB |

即使调用方自定义 `Limits`，也不能超过 256 MiB 的硬内存上限或
`HardMaxDepth`。因此小输入无法通过超深递归消耗无界栈空间。

稳定错误分类：

| 分类 | 含义 |
| --- | --- |
| `truncated` | 连固定魔数或节点头都不完整 |
| `bad_magic` | 版本魔数不匹配 |
| `bad_width` | 元素宽度不属于 `{0,1,2,4,8}` |
| `size_overflow` | `count * width` 溢出 |
| `declared_size` | 声明跨度超过剩余输入 |
| `depth_limit` | 超过递归深度预算 |
| `node_limit` | 超过节点预算 |
| `child_limit` | 超过子槽位预算 |
| `element_limit` | 超过元素或叶子字节预算 |
| `input_limit` | 超过输入预算 |
| `memory_limit` | 输入加解析元数据超过预算 |
| `trailing_bytes` | 根节点后存在未消费字节 |

错误是 `*boundednested.Error`，包含稳定 `Code`、绝对 `Offset`、`Depth`、
`Width`、`Declared` 和 `Limit`。

## API

```go
root, err := boundednested.Parse(data)
if err != nil {
	var classified *boundednested.Error
	if errors.As(err, &classified) {
		// classified.Code 是稳定分类。
	}
}

if root.IsArray() {
	child, ok := root.Child(0) // 越界、类型不符或 nil 都返回 false
}
if root.IsLeaf() {
	value, ok := root.Uint64At(0) // 永不越界 panic
}

limits := boundednested.DefaultLimits()
limits.MaxDepth = 16
root, err = boundednested.ParseWithLimits(data, limits)
```

编码与测试夹具：

```go
leaf, _ := boundednested.NewLeaf(4, []uint64{1, 2, 3})
tree := boundednested.NewArray(leaf)
data, _ := boundednested.Encode(tree)
```

## 验收

```sh
go test ./... -count=1
go test -race ./... -count=1
go test . -fuzz=FuzzParse -fuzztime=10s
go run ./cmd/bnaccept -output artifacts/acceptance-report.json
```

验收器执行：

- 100,000 个确定性合法嵌套数组：编码、解析、双次校验和比较。
- 100,000 个畸形输入：截断、巨大叶子声明、巨大子节点声明、坏宽度、
  坏魔数、尾随字节、超深炸弹和截短叶子 payload。
- 100,000 次刻意越界访问，统计成功越界或 panic。
- 巨大子节点声明下每次拒绝的分配对象数，验证不按未验证尺寸分配。
- 同进程对比“仅边界检查”的基线解析器和有界解析器；3 轮中位数，
  要求顺序与 4 worker 并行的总耗时均不超过基线 125%。
- 并发度按并行加速比之比计算，要求不低于基线 75%。
- `getrusage(RUSAGE_SELF).ru_maxrss` 峰值 RSS，要求不超过 256 MiB。

最近一次报告见 `artifacts/acceptance-report.json`。时间比值依赖 CPU 和负载，
复跑以同一进程、同一输入池和三轮中位数为准。

## 代码结构

- `format.go`：线格式常量、预算、节点安全访问和稳定错误分类。
- `parse.go`：单趟零拷贝解析与所有分配前检查。
- `encode.go`：规范编码器和树预检。
- `parse_test.go`、`fuzz_test.go`：边界、预算、并发、模糊测试。
- `benchmark_test.go`：有界解析与基线解析基准。
- `internal/baseline/`：仅供对比的边界检查基线。
- `internal/corpus/`：确定性合法语料与校验和。
- `cmd/bnaccept/`：完整量化验收器。
