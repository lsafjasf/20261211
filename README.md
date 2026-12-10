# 跨块回溯引用校验解码器

`blockcodec` 是一个零第三方依赖的 C++20 原始 LZ4 块解码器。它在保留标准
LZ4 序列语义（重叠复制、16 位回溯距离）的基础上，增加了跨块历史窗口和块级
事务校验：

- `CrossBlock`：回溯距离可引用此前已成功提交的块，但必须同时满足
  `distance <= window_size` 与 `distance <= 当前块已产出字节 + 历史窗口字节`。
- `BlockLocal`：每块独立解码，用于基线测试或不允许跨块引用的场景。
- 每个块先解码到暂存缓冲；结构、距离、输出上限和声明长度全部通过后才提交
  历史和输出。任何失败块都不会留下部分输出，也不会改变下一块可见的历史。

## 验收结果

本机 Release 构建（GCC 15.2，Linux）实测：

| 要求 | 门禁 | 实测 |
| --- | --- | --- |
| 合法块还原率 | 100% | 384/384 基准块 + 320 个随机跨块/重叠块全部逐字节一致 |
| 越界引用识别率 | 100% | 2000/2000 基准坏块 + 600 个随机坏块全部拒绝且分类正确 |
| 峰值内存 | ≤ 256 MiB | 9.9 MiB（`/proc/self/status` 的 `VmHWM`） |
| 严格模式吞吐 | ≥ 基线 65% | 796.1 MiB/s，基线 782.9 MiB/s，比值 1.017 |
| 坏块隔离 | 0 污染 | 坏块后历史大小不变，后继块仍从最后一个好块解码 |

数据由 `./build/blockcodec_bench` 重新生成到
`artifacts/benchmark.json`。基准工作负载为 4 MiB 块，包含两次大匹配
（其中一次距离 1 的重叠复制）；严格模式与块内基线使用同一负载。
单元测试另有 10,000 个随机字节块在 ASan/UBSan 下做内存安全回归。

## 构建与运行

```bash
cmake -S . -B build -DCMAKE_BUILD_TYPE=Release
cmake --build build -j

ctest --test-dir build --output-on-failure
./build/blockcodec_bench

# 或
make test
make bench
```

CLI 读取 `BLK1` 容器并验证或写出解码数据：

```bash
# 验证整个容器；退出码 0 表示全部块合法
./build/blockdec --validate stream.blk1

# 严格跨块模式解码，遇到坏块继续读取下一块
./build/blockdec stream.blk1 restored.bin

# 遇到第一个坏块立即停止；后续块不再处理
./build/blockdec --stop-on-error stream.blk1 restored.bin

# 关闭跨块历史，按每块独立模式解码
./build/blockdec --block-local stream.blk1 restored.bin
```

退出码：`0` 全部成功，`2` 有块被拒绝但容器结构完整，`3` 容器结构错误。
统计信息写到标准错误，因此 `OUTPUT=-` 时标准输出只包含解码字节。

## `BLK1` 容器

所有整数均为小端：

```text
"BLK1"
repeat:
  u32 compressed_size
  u32 decoded_size
  u8  payload[compressed_size]
u32 0xffffffff                 // 结束标记
```

每个 `payload` 是一个原始 LZ4 block sequence。`decoded_size` 在提交前校验；
不一致时整个块被拒绝。容器解码是流式的，不会把全部输出保存在内存中。

## API

```cpp
#include "blockcodec/decoder.hpp"

blockcodec::DecodeOptions options;
options.mode = blockcodec::ValidationMode::CrossBlock;
options.window_size = 65536;                 // 1..65536
options.max_block_output = 32U * 1024U * 1024U;
options.max_block_input = 32U * 1024U * 1024U;

blockcodec::Decoder decoder(options);
auto result = decoder.decode(raw_lz4_block);
if (result.ok()) {
    consume(decoder.output());               // 有效至下一次 decode/validate
}
// 失败时 decoder.output() 为空，历史保持在上一个成功块之后。
```

`decode(block, expected_size)` 会在提交前校验输出长度；
`validate(block)` 执行全部检查但不改变历史。`RawBlockBuilder` 用于在测试和
工具中构造精确的合法/非法序列，`container.hpp` 提供流式容器读写接口。

## 校验顺序

1. 压缩块大小不超过 `max_block_input`。
2. token、长度扩展、字面量和 offset 不越出输入边界，长度计算不溢出。
3. offset 非零且不超过配置窗口。
4. offset 不超过当前块已产出字节与已提交历史之和（截断窗口检查）。
5. 匹配输出不突破 `max_block_output`。
6. 解码完成后的长度与声明长度一致。
7. 全部通过后一次性追加历史；否则丢弃暂存输出。

默认窗口为 64 KiB，默认单块输入/输出上限各为 32 MiB。历史窗口使用连续
缓冲并在每次提交时裁剪到窗口大小，因此长期解码内存不会随总输出量增长。

## 目录

- `include/blockcodec/decoder.hpp`：解码器、错误分类、统计
- `include/blockcodec/container.hpp`：`BLK1` 流式容器
- `include/blockcodec/raw_block.hpp`：原始 LZ4 块构造器
- `src/decoder.cpp`：事务解析、跨块窗口、重叠复制
- `tests/decoder_test.cpp`：边界用例、随机合法语料、坏块隔离
- `bench/benchmark.cpp`：吞吐、还原率、越界识别与峰值 RSS
