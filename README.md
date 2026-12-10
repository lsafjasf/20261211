# WAL 分层损坏地图与局部恢复

这是一个可直接运行的 WAL 恢复原型。扫描器输出三层损坏地图：

- 段层：段头、记录组、段尾目录、段尾区段及字节覆盖情况。
- 记录组层：组偏移、长度、事务、LSN、标志、CRC 校验结果和损坏原因。
- 事务层：事务包含的组、损坏组、可恢复性及不完整原因。

报告同时提供 `unknown_bytes` 和 `unattributed_bytes`。任何未覆盖字节都会显式计入未知区域，默认命令直接失败，不会把“无法判断”当作健康。

## 快速开始

```bash
go test ./...
go build -o walmap ./cmd/walmap

./walmap generate \
  --dir ./data/wal \
  --txns 65536 \
  --groups-per-tx 4 \
  --payload 2048 \
  --manifest ./data/manifest.json

./walmap map \
  --dir ./data/wal \
  --out ./data/corruption-map.json \
  --deadline 5s \
  --memory 256

./walmap recover \
  --dir ./data/wal \
  --report ./data/corruption-map.json \
  --all-healthy \
  --out ./data/recovered.bin \
  --manifest ./data/recovery-plan.json
```

`map` 默认要求 `exact=true`；如仅需诊断，可加 `--require-exact=false`。

## 局部恢复选择

`recover` 可按事务、段或记录组选择：

```bash
# 指定完整健康事务
./walmap recover --tx 3,8,21 --out recovered.bin

# 指定段内的健康组
./walmap recover --segments 2,3 --out segment.bin

# 指定记录组
./walmap recover --groups 17,18,25 --out groups.bin

# 跳过选择器中的损坏项
./walmap recover --segments 2,3 --skip-unhealthy --out segment.bin
```

事务选择是原子的：事务未提交或含损坏组时默认拒绝。段/组选择是物理选择，健康组会输出，结果中的 `partial_transactions` 会列出被截断的事务。

## 一致性规则

- 每个组头包含负载 CRC32C，段尾目录再次记录组位置、事务和 CRC。
- 组头与段尾目录交叉校验；目录损坏时可按组头顺序重建地图。
- 负载、组头、段头、目录、段尾和尾部截断都有对应测试。
- 所有字节按“段头 + 组范围 + 目录 + 段尾”计算并集；并集之外强制标记为 `unattributed`。
- 事务只有在全部组健康、首组含 `Begin`、末组含 `Commit` 时才可恢复。
- 事务数据被判定损坏时，整个事务不参与原子恢复。

测试包含固定故障注入和 60 处确定性随机单字节损坏，均对比独立生成清单的真值：组级损坏集合、事务可恢复性和字节覆盖完全一致。

## 性能验收

在本机（Linux，20 核，Go 1.27）上用以下数据集验收：

- 560,988,880 字节，9 个段，262,144 个组，65,536 个事务。

结果：

- `map`：约 0.48 秒生成 61 MB JSON，峰值 RSS 86,964 KiB（约 85 MiB）。
- `bench`：报告生成约 0.46 秒，峰值 RSS 约 87 MiB。
- 回放：基线约 3,452 MiB/s，启用地图查找约 3,387 MiB/s，吞吐保留约 98.1%。

复现：

```bash
d=$(mktemp -d)
./walmap generate --dir "$d/wal" --txns 65536 --groups-per-tx 4 \
  --payload 2048 --segment-bytes 67108864
/usr/bin/time -v ./walmap map --dir "$d/wal" --out "$d/map.json"
./walmap bench --dir "$d/wal" --deadline 5s --memory 256 --repeats 10
```

`bench` 的保留率定义为“启用地图查找的回放吞吐 / 无地图基线吞吐”，门槛为 85%。报告耗时包含扫描和流式 JSON 编码；`map` 另包含落盘。

## 线格式

段文件名为 `wal-%08d.seg`，所有整数为小端，校验为 CRC32C（Castagnoli）。

| 区域 | 大小 | 内容 |
| --- | ---: | --- |
| 段头 | 40 B | magic、版本、段号、base LSN、组数、CRC |
| 记录组 | 52 B + 负载 | magic、组号、事务号、LSN、记录数、长度、标志、负载 CRC、头 CRC |
| 段尾目录 | 40 B/组 | 组号、事务号、偏移、长度、负载 CRC、标志 |
| 段尾 | 40 B | 目录位置/长度/CRC、footer CRC |

## 已知边界

如果同一局部的所有冗余元数据（组头、目录、段尾）同时被不可逆破坏，格式本身无法还原事务归属。扫描器不会猜测，而是把对应字节计入 `unattributed` 并令 `exact=false`；默认 `map` 命令会拒绝成功。该行为保证不会产生虚假的健康事务。
