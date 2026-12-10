# versioned-ext-frame

面向二进制记录流的版本化扩展注册与解析。记录采用长度前缀分帧，扩展采用
`id + version + flags + payload_len` 的 TLV 布局；解析器只跳过未知扩展自身，
其余扩展及下一条记录继续解析。

## 核心行为

- 未知扩展：保留在扩展链中的原始位置与载荷，不调用任何解码器，不影响后续扩展。
- 合法扩展链：已知/未知扩展的数量、顺序、`id`、`version`、`flags` 和载荷逐字节还原。
- 冲突分类：同一扩展 ID 的注册结果稳定落入升级、重复注册、版本回退三类。
- 相邻记录隔离：帧长度在记录头中明确；记录内扩展损坏时，流读取器消费完整帧后报错，
  下一次读取仍从下一帧开始。
- 有界内存：流式读取器一次只保留一条记录体，默认单记录体上限 8 MiB。

## 快速使用

```rust
use vex_frame::{
    decode_record, encode_record_v1, ExtensionInput, ExtensionRegistry,
};

let mut registry = ExtensionRegistry::new();
registry.register(1, 1).unwrap();
registry.register(1, 2).unwrap();

let bytes = encode_record_v1(
    b"core",
    &[
        ExtensionInput::new(1, 1, b"known"),
        ExtensionInput::new(99, 7, b"unknown"),
    ],
)
.unwrap();

let (record, consumed) = decode_record(&bytes, &registry).unwrap();
assert_eq!(record.core, b"core");
assert_eq!(record.extensions[0].payload, b"known");
assert_eq!(record.extensions[1].payload, b"unknown");
assert_eq!(record.unknown_count(), 1);
assert_eq!(consumed, bytes.len());
```

流式场景使用 `RecordReader`：

```rust
use std::io::Cursor;
use vex_frame::{ExtensionRegistry, RecordReader};

fn read_stream(stream: Vec<u8>) -> Result<(), vex_frame::StreamError> {
    let registry = ExtensionRegistry::new();
    let mut reader = RecordReader::new(Cursor::new(stream));
    while let Some(record) = reader.next_record(&registry)? {
        println!("{} extensions", record.extensions.len());
    }
    Ok(())
}
```

## 注册冲突

每个扩展 ID 有一个活动版本。冲突判定顺序固定如下，冲突不修改注册表：

| 条件 | 结果 |
| --- | --- |
| 该 ID 尚未注册 | `Ok(Registration)` |
| `attempted > active` | `Ok(Registration)`，原活动版本保留为可解析历史 |
| `attempted == active` | `DuplicateRegistration` |
| `attempted < active` | `VersionRollback` |

因此重复尝试同一注册得到同一分类，版本回退不会改变活动版本。已接受的历史版本仍可用于
解析旧记录。

## 验收

```bash
cargo test
cargo clippy --all-targets -- -D warnings
cargo fmt -- --check
cargo run --release --bin vexbench -- --check
```

`vexbench` 将同一逻辑记录流分别交给旧的结构扫描路径与新的版本感知解析器，检查解析吞吐
不低于基线的 90%，并在 Linux 上读取 `VmHWM` 检查峰值 RSS 不超过 128 MiB。基准流按需
生成，不把完整输入载入内存。

线格式、长度上限和错误分类见 `docs/FORMAT.md`。
