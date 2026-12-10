# 流式调色板解码器

该实现处理可并发切换的调色板索引流。解码帧在开始时固定一个不可变
`palette_id + palette_version` 快照，切换只会替换注册表指针；已经开始解码的帧
继续使用旧快照，因此不会出现跨色板串色。

## 验收约束

| 指标 | 实现与验证 |
| --- | --- |
| 合法像素还原率 100% | 所有 1/2/4/8/12/16 位索引宽度逐像素比对；不匹配即测试失败 |
| 非法索引拒绝率 100% | 非法索引返回 `kInvalidIndex`；`DecodeStream` 不提交任何新像素 |
| 跨色板串色为零 | 每帧固定快照；并发切换测试逐像素核对所属色板 |
| 吞吐下降不超过 10% | 8 位全填满色板下与无校验直接查表对比，门槛为 `safe/raw >= 0.90` |
| 内存不超过 96 MB | `bench` 读取 `VmHWM`，超过 `96 MiB` 即失败 |

## 校验规则

发布色板或解析流时执行以下严格校验：

- 颜色空间版本必须等于 `kColorSpaceVersion`（当前为 `1`）。
- 索引宽度必须在 `[1, 16]`；调色板、流头和帧头必须一致。
- 调色板项数必须为 `1..2^index_width`，不能为空或超出索引空间。
- 调色板中不能出现重复的 RGBA 项。
- 同一 `palette_id + palette_version` 不能以不同内容重复发布。
- 严格流中的 `(palette_id, palette_version)` 只能定义一次；同一 ID 的不同版本可以共存，帧按版本固定快照。
- 帧的打包长度必须精确等于 `ceil(pixel_count * index_width / 8)`；尾部填充位必须为零。

## 并发模型

`PaletteRegistry` 使用 `shared_mutex` 保护 ID 到不可变 `shared_ptr<const Palette>`
的映射。解码器在 `BeginFrame` 时按帧头的 ID 和版本取出并持有快照：

1. 切换发生在取快照前：新帧使用新版本。
2. 切换发生在取快照后：该帧继续使用旧版本。
3. 帧进行中永远不读取“当前活动色板”，所以版本切换不会混合颜色。

`StreamingDecoder` 本身由单线程持有；不同解码器可共享同一个注册表，并与
`Publish`、`MakeActive` 并发执行。

## 二进制流格式

整数均为小端序。流头固定 16 字节：

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| magic | `u8[4]` | `PLT1` |
| color_space_version | `u8` | 必须为 1 |
| index_width | `u8` | 全流统一，`1..16` |
| reserved | `u16` | 必须为 0 |
| palette_count | `u32` | 至少为 1 |
| frame_count | `u32` | 帧数量 |

每个色板记录：

```text
u32 palette_id
u32 palette_version
u8  color_space_version
u8  index_width
u16 reserved
u32 color_count
u8  rgba[color_count][4]
```

每个帧记录：

```text
u32 palette_id
u32 palette_version
u8  index_width
u8  reserved_byte
u16 reserved
u32 pixel_count
u32 packed_bytes
u8  packed_indices[packed_bytes]
```

索引按 MSB-first 位打包；流的整体解析是原子的，失败时不会提交新像素。

## 使用

```cpp
#include "palette_codec.h"

namespace pc = palette_codec;

pc::Error error;
auto palette = pc::Palette::Create(
    1, 1, pc::kColorSpaceVersion, 8,
    /* 256 个唯一 RGBA 颜色 */ colors, &error);

pc::PaletteRegistry registry;
registry.Publish(palette, &error);

pc::StreamingDecoder decoder(registry);
decoder.BeginFrame({1, 1, 8, pixel_count}, &error);
decoder.DecodeChunk(packed.data(), packed.size(), output.data(),
                    output.size(), &written, &consumed, &error);
decoder.FinishFrame(&error);
```

`DecodeChunk` 支持任意字节边界的分块，要求输入与输出缓冲不重叠。输出容量不足时
返回 `kOutputTooSmall`，同时给出已写像素数和已消费字节数，可用剩余输入和输出继续
解码。任何帧级错误都要求调用方丢弃该帧输出；严格流 `DecodeStream` 在返回失败时
保证已有像素数组不变。

## 构建与验证

```bash
make verify   # 单元测试 + 吞吐/内存门槛
make test
make bench
make asan     # AddressSanitizer + UndefinedBehaviorSanitizer
```

`test` 会输出合法像素数、还原错误数、非法索引拒绝数和并发核对像素数；`bench`
会输出安全路径/原始直查吞吐比以及 `VmHWM`。当前实现单次本地验收为 149632 个合法
像素零误差、828/828 个非法索引被拒绝、约 12.8 MiB 峰值 RSS。

仓库没有第三方运行时依赖，要求支持 C++17 的编译器及 POSIX 线程。
