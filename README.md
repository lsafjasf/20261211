# 字典编码位图快照

一个 C++17 字典编码实现：字符串键映射为单调递增的 32 位 ID，并在同一快照中保存
插入位图与删除位图。实现重点不是“删除即覆盖”，而是让墓碑状态可审计、可修复，
同时保证任何越界 ID 或已删除 ID 都不会被还原成值。

## 目标与保证

- `decode(id)` 先检查 `id < capacity`，再要求插入位为 1、删除位为 0。
- 删除会清除插入位、设置删除位并移除哈希索引；旧 ID 永久失效，不会被后续插入复用。
- 快照加载支持两种一致性模式：
  - `strict`：两套位图重叠、记录缺失或记录悬空时直接拒绝加载。
  - `repair`：删除位优先；清除冲突的插入位、丢弃墓碑记录、清理悬空记录并补齐缺失位。
- 快照包含长度、边界、重复记录和校验和检查。
- 字典内存、哈希表扩容和键存储扩容都在分配前检查上限，默认上限为 512 MB。

## 构建与测试

```bash
make -j4 all
make test
make bench
```

也可以使用 CMake：

```bash
cmake -S . -B build-cmake -DCMAKE_BUILD_TYPE=Release
cmake --build build-cmake -j4
ctest --test-dir build-cmake --output-on-failure
```

`make test` 覆盖位图一致性、删除墓碑、越界解码、批量键还原、校验和损坏和随机增删。
`make bench` 默认生成 200 万键并删除约 10%，输出加载时间、内存与正确性指标。

## CLI

```bash
# 生成快照：1 万键，每 10 个删除 1 个
./build/dictdb build /tmp/demo.bin \
  --count 10000 --delete-every 10 --mode repair

# 严格检查位图、记录和索引
./build/dictdb verify /tmp/demo.bin --mode strict

# 已删除 ID 输出 null，退出码为 1
./build/dictdb decode /tmp/demo.bin 0

# 按字符串键查询
./build/dictdb get /tmp/demo.bin key-0000000000000011
```

`inspect` 与 `verify` 输出 JSON，包括 `insertion_only`、`deletion_only`、`overlap`、
`missing_records`、`dangling_records`、`index_mismatches` 和各部分内存占用。
`--no-checksum` 仅用于故障排查，不建议用于正常加载。

## 内存模型

索引由三部分组成：

- 插入位图和删除位图：每套 `ceil(capacity / 64) * 8` 字节。
- 固定条目表：每个容量槽 16 字节，保存键偏移、长度和哈希。
- 开放寻址哈希桶：每个桶 4 字节，负载因子不超过 0.75。

键文本集中存放在连续 arena 中。扩容采用“先检查峰值、再分配”的策略，默认
`max_memory_bytes = 512 MiB`。超过限制时构造或加载会抛出 `DictionaryError`，
而不是先分配再失败。

## API 示例

```cpp
#include "dictionary/dictionary.hpp"

dictenc::Dictionary dictionary(100000);
dictenc::Id id = dictenc::kInvalidId;
dictionary.insert("alpha", &id);

auto value = dictionary.decode(id);  // optional<string_view>
dictionary.erase("alpha");
bool stale = dictionary.decode(id).has_value();  // false

dictionary.save("dict.bin");
dictenc::LoadOptions options;
options.mode = dictenc::ConsistencyMode::Repair;
options.max_memory_bytes = 512ULL * 1024 * 1024;
auto loaded = dictenc::Dictionary::load("dict.bin", options);
```

## 快照格式

所有整数均为小端序，固定头 64 字节：

| 偏移 | 长度 | 内容 |
| ---: | ---: | --- |
| 0 | 8 | magic `DICTBM01` |
| 8 | 2 | 版本 |
| 10 | 2 | 头长度 |
| 12 | 1 | 写入时的模式 |
| 16 | 4 | capacity |
| 20 | 4 | 活跃记录数 |
| 24 | 4 | next id |
| 32 | 8 | 每套位图的 64 位字数 |
| 40 | 8 | payload 长度 |
| 48 | 8 | FNV-1a 校验和 |
| 64 | - | 插入位图、删除位图、活跃记录 |

记录格式为 `id:u32, length:u32, key bytes`。删除记录不写入 payload，但对应删除位
和 `next id` 会保留，因此加载后旧 ID 仍然不可用。校验和覆盖“校验和字段置零的头部 +
完整 payload”。

## 基准结果

在当前环境执行：

```bash
./build/dictionary_bench --count 2000000 --delete-every 10 \
  --load-seconds 4 --max-memory-mb 512
```

结果：

```text
active=1,800,000
load_seconds=0.325
recovery_rate=100%
deleted_resurrections=0
out_of_bounds_hits=0
memory_bytes=119,127,216
index_bytes=52,527,216
index/key ratio=0.789
peak_rss=266,428,416 bytes
```

因此加载时间、索引额外内存和 512 MB 总内存约束均满足。
