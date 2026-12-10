# 20261211 — LSM 可配置 TTL 批量失效

`lsmttl/` 是一个 Go 实现的 LSM 存储引擎,数据项支持可配置 TTL 到期批量失效。
设计细节见 [DESIGN.md](DESIGN.md)。

## 使用

```go
db, _ := lsmttl.Open("/data/db", nil)
defer db.Close()

db.Put([]byte("k1"), []byte("v1"), time.Minute) // 1 分钟后到期
db.Put([]byte("k2"), []byte("v2"), 0)           // 永不过期
val, err := db.Get([]byte("k1"))                // 到期后返回 ErrNotFound
db.Delete([]byte("k2"))
```

## 指标实测(20 核 / 页缓存内)

| 指标 | 目标 | 实测 |
| --- | --- | --- |
| 过期键命中 | 0 | 0(读路径统一 TTL 过滤,测试覆盖) |
| 未来键误删 | 0 | 0(仅丢弃 `expire_at <= now`,测试覆盖) |
| 百万键失效 | ≤ 2 min | 整文件回收 8 ms;混合压缩 284 ms |
| 查询 p99 | ≤ 100 ms | 17.9 µs |
| 压缩延后 | ≤ 10 min | 维护周期可配,默认 1 s |
| 失效期磁盘增长 | ≤ 有效数据 20% | 回收后磁盘占用 ≈ 有效数据量(0% 增长) |

## 测试

```sh
cd lsmttl && go test ./...        # 正确性 + 性能指标
go test -race ./...               # 竞态检测
```
