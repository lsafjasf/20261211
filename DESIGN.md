# LSM-TTL 设计文档

目标:LSM 数据项支持可配置 TTL 到期批量失效。

## 指标与对应设计

| 指标 | 设计手段 |
| --- | --- |
| 过期键命中 = 0 | 读路径在 memtable 与每层 SSTable 命中后统一按 `expire_at <= now` 过滤,过期即 NotFound |
| 未来键误删 = 0 | 压缩/回收仅丢弃 `expire_at <= now` 的条目;整文件回收要求文件级 `max_expire_at <= now` |
| 百万键失效 ≤ 2 分钟 | 两级失效:整文件过期直接删文件(O(1)/文件);后台 TTL 压缩批量合并丢弃过期条目 |
| 查询 p99 ≤ 100ms | 稀疏索引 + 布隆过滤器,点查至多 1 次磁盘随机读;memtable 跳表 O(log n) |
| 压缩可延后 ≤ 10 分钟 | 后台压缩调度周期可配置,默认远小于 10 分钟 |
| 失效期磁盘增长 ≤ 有效数据 20% | 过期文件在回收周期内物理删除;压缩及时合并冗余版本,空间放大有界 |

## 记录格式

每条记录:`seq(8B) | flags(1B: tombstone) | expire_at(8B, unix nano, 0=永不过期) | klen(4B) | vlen(4B) | key | value`

- `expire_at` 为绝对到期时间,写入时由 `now + TTL` 计算,避免相对 TTL 在压缩时的歧义。
- 同一 key 多版本以 `seq` 单调递增区分,读路径取最大 seq。

## 失效语义

- **读时失效**(正确性底线):任何路径读到 `expire_at <= now` 的记录都视为不存在。
- **写时回收**(空间底线):后台 TTL 压缩把过期条目物理丢弃;整文件过期时直接删除文件。
- 二者结合:读时过滤保证零过期命中,写时回收保证磁盘增长有界。

## 目录结构

- `record.go` 记录编解码
- `wal.go` 预写日志
- `memtable.go` 跳表 memtable
- `sstable.go` SSTable 构建/读取(稀疏索引 + 布隆过滤)
- `manifest.go` 版本元数据(层级、文件 TTL 范围)
- `compact.go` TTL 感知压缩与整文件回收
- `db.go` DB 门面:Put/Get/Delete/批量失效调度
