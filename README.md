# 可追加文件：逆序尾标联合校验

面向追加写日志的尾部恢复参考实现。每个提交记录由“记录头 + 负载 + 尾帧”组成，
尾帧同时携带：

- 逆序尾标：记录魔数的反序字节位于文件最后 8 字节。
- 记录长度：尾帧记录整帧长度，可反推负载长度和记录起点。
- 文件尾偏移：记录写入时的物理 EOF，必须与当前文件大小一致。

三者联合校验，并与记录头、上一帧尾帧和 CRC32C 交叉验证。健康文件走 O(1)
尾读快开；损坏文件按半写尾、旧尾、伪造尾分别分类，并给出精确字节区间。

## 快速开始

```bash
go test ./...
go build -o bin/tailfile ./cmd/tailfile

./bin/tailfile generate \
  --path ./data/app.log \
  --records 16384 \
  --payload 65536

./bin/tailfile open --path ./data/app.log
./bin/tailfile verify --path ./data/app.log
```

若本机 `/tmp` 空间紧张，可先执行 `mkdir -p .tmp`，并用
`TMPDIR=$PWD/.tmp go test ./...` 构建。

`open` 只验证文件头、当前尾帧、末记录头、上一尾帧和末负载 CRC。`verify`
顺序扫描全部记录。损坏时两个命令都会输出分类、错误偏移、错误长度和可恢复前缀
终点；`open`/`verify` 以非零状态退出，便于脚本门禁。

## 线格式

所有整数为小端，校验为 CRC32C（Castagnoli）。

| 区域 | 大小 | 字段 |
| --- | ---: | --- |
| 文件头 | 32 B | magic `APNDF001`、版本、头长度、首记录偏移、标志、头 CRC |
| 记录头 | 40 B | magic `APNDREC1`、序号、负载长度、记录起点、负载 CRC、头 CRC |
| 负载 | N B | 调用方数据 |
| 尾帧 | 48 B | 序号、整帧长度、记录起点、文件尾偏移、负载 CRC、尾帧 CRC、反序 magic |

记录魔数为 `APNDREC1`，尾帧最后 8 字节为 `1CERDNPA`，即其逆序。读取方从
EOF 反向读取尾帧，先匹配逆序尾标，再读取长度和偏移。

尾帧中的不变量：

```text
record_len = 40 + payload_len + 48
record_start = file_end - record_len
file_end = 当前物理文件大小
tail_magic = reverse(record_magic)
```

任一不变量、CRC、记录头字段或序号链不匹配，均不会被视为健康尾。

## 尾部分类

分类看“最后一条已提交记录之后”的字节，不复用“无法判断”作为健康结果。

| 分类 | 判定 | 错误区间 |
| --- | --- | --- |
| `half-written` | 记录头/负载/尾帧被 EOF 截断，且已出现的字段符合当前序号和起点 | 最后提交末尾到 EOF |
| `stale` | 完整且 CRC 有效的旧尾帧/旧帧，序号更旧或声明的 `file_end` 不等于当前 EOF；也含尾部零填充 | 旧尾起点或最后提交末尾到 EOF |
| `forged` | 尾标存在但 CRC 失败、序号指向未来、长度/起点不可能，或非零垃圾伪装成尾 | 伪造尾或垃圾区起点到 EOF |

另有 `record-corrupt` 和 `header-corrupt` 用于负载 CRC 或文件头错误。

判定顺序：

1. 按当前期望序号检查尾部记录头；不足一帧时判断是否为可信前缀，是则半写尾。
2. 检查 EOF 处完整尾帧；CRC 有效但语义过期归旧尾，CRC 失败或语义不可能归伪造尾。
3. 在尾部窗口查找完整旧尾帧；零填充归旧尾，其余非零垃圾归伪造尾。

错误定位以字节区间 `[offset, offset+length)` 输出，故障注入测试逐字节比对期望区间。

## CLI

```bash
# 健康快开，输出 open_us、last_seq、缓存统计
./bin/tailfile open --path ./data/app.log --cache-mb 64

# 全量扫描，输出 JSON 报告
./bin/tailfile verify --path ./data/app.log --cache-mb 64

# 100 个确定性故障样本 + SLO 门禁
./bin/tailfile bench \
  --dir ./data/bench \
  --open-size-mb 256 \
  --corpus-size-mb 32 \
  --cache-mb 64
```

`bench` 会写出 `data/bench/slo-report.json`。门禁项：

- 健康打开最大耗时 `<= 2,000,000 us`。
- 故障分类与定位准确率 `= 100%`。
- 联合校验扫描相对“顺序读取 + CRC”基线额外耗时 `<= 10%`。
- 缓存峰值 `<= min(--cache-mb, 128 MiB)`。

## 实现

- `internal/format`：固定布局、CRC、编解码。
- `internal/tailfile/writer.go`：先写记录头和负载，最后写尾帧；尾帧落盘前崩溃会留下可识别的半写尾。
- `internal/tailfile/open.go`：只读文件头、末尾帧、末记录头、上一尾帧和末负载。
- `internal/tailfile/verify.go`：1 MiB 顺序缓冲，`Peek/Discard` 零拷贝解析，失败后随机读取定位。
- `internal/tailfile/diagnose.go`：半写/旧/伪造尾分类与精确区间。
- `internal/tailfile/cache.go`：64 KiB 页 LRU，默认 64 MiB，硬上限 128 MiB。

健康快开的时间与文件总大小基本无关，只与末记录负载和缓存页大小有关。

## 验收结果

本机（Linux，20 核，Go 1.27）实测：

| 项目 | 结果 |
| --- | --- |
| 1 GiB 健康文件 `open` | 首次 134 ms；页缓存热时约 1.6 ms；RSS 约 4.4 MiB |
| 64 MiB 单测快开 | 通过 `< 2 s` 断言 |
| 故障语料 | 100/100，准确率 100% |
| 分类覆盖 | 半写尾 40、旧尾 30、伪造尾 30 |
| 256 MiB 校验扫描 | 7 次交替配对中位数 1.2%–6.2%，最近一次 1.2% |
| 64 MiB 缓存上限 | 峰值 32 MiB，低于 64 MiB 限额 |
| 缓存硬上限 | 超限配置被钳制到 128 MiB |

复现：

```bash
go test ./...
go build -o bin/tailfile ./cmd/tailfile
./bin/tailfile bench --dir ./data/bench --open-size-mb 256 \
  --corpus-size-mb 32 --cache-mb 64
```

## 已知边界

- `open` 是尾部快路径，不证明全文件无损；需要全量证明时调用 `verify`。
- 如果攻击者能重新计算全部 CRC，并伪造一条序号连续、起点和 EOF 都自洽的完整记录，
  仅靠格式内冗余无法与真实追加区分，需要外部认证或签名。
- 扫描内存由 1 MiB 顺序缓冲和有界页缓存控制；单条负载上限默认 16 MiB，
  硬上限 64 MiB，因此不会随文件大小线性占用内存。
