# 设计说明：证书代际共存与热切换

## 1. 核心模型

证书以**代际（Generation）**为单位管理，每代包含不可变 ID 与完整证书链。
任意时刻代际处于两种状态之一：

- `active`：全局唯一，新握手只允许下发这一代；
- `retiring`：被轮换下来的旧代际，证书链继续驻留内存，直到共存窗口结束。

所有代际保存在一个不可变 `snapshot` 中，轮换/退役都采用**写时复制 +
`atomic.Pointer.Store`** 发布新快照。读路径（每次 TLS ClientHello）因此
完全无锁、无分配，天然避免“半新半旧”的中间态。

## 2. 热切换为何不中断连接

Go 的 `crypto/tls` 在 `tls.Config.GetCertificate` 回调中按次选取证书。
服务端只在启动时构建一次 `tls.Config`，轮换操作不关闭 listener、不替换
config 指针，仅交换 manager 内部快照：

1. 新快照把旧 active 标记为 `retiring` 并写入卸载截止时间（now + TTL）；
2. 新代际成为唯一 active，原子发布；
3. 此后新的 ClientHello 立即拿到新证书，已完成握手的连接继续持有旧的
   连接级加密状态，与 manager 后续任何操作无关。

退役动作只从内存 map 删除旧证书链，Go GC 回收前存量连接的 TLS 状态
（会话密钥、连接状态机）独立存在，因此旧连接不会被强制关闭。

## 3. 30 分钟退出机制

每个进入 `retiring` 的代际注册一个独立定时器 goroutine（正常情况下最多
1 个，连续快速轮换时数量等于在窗内的旧代数）。到期后在同一把写锁内
复制快照并移除该代际；`Stop` 关闭 `stopCh` 即可批量取消所有定时器。
默认 TTL 为 30 分钟，通过 `WithRetireTTL` 或 `-retire-ttl` 覆盖（测试用短 TTL）。

## 4. SLO 达成论证

| SLO | 机制保证 | 测试验证 |
| --- | --- | --- |
| 握手失败 = 0 | 轮换不触碰 listener 与连接；新证书在发布前完成解析与 Leaf 缓存 | 256 次握手与 8 轮并发轮换全程零失败 |
| 错代证书 = 0 | `GetCertificate` 只返回快照中的唯一 active；不存在多证书选择分支 | 每次轮换后探针断言叶子代际 ID；并发期只允许出现切换前后两个合法 ID |
| 切换 ≤ 3 s | 一次 map 复制 + 原子指针写，微秒级 | 实测端到端约 3 ms（含探测握手），断言 3 s |
| p99 ≤ 120 ms | 热路径仅一次原子读 + 返回指针，2.8 ns/op、0 分配 | 500 样本直方图 p99 = 5 ms |
| 内存 ≤ 32 MB | 证书链为 ECDSA P-256，单代约数 KB；快照复用未退役代际 | 堆增量断言 ≤ 32 MB，实测约 0；轮换单次分配 6.6 KB |
| CPU ≤ 10% | 选证无锁无分配，轮换为低频运维操作 | `BenchmarkGetCertificate` 2.8 ns/op |
| 旧证 30 分钟退出 | 每代独立定时器，TTL 可配且默认 30m | 短 TTL 下验证自动卸载与指标计数 |
| 会话不中断 | 连接级 TLS 状态与 manager 解耦 | 旧连接跨轮换、跨退役两次 echo 校验 |

## 5. 可观测性

`Metrics` 以 Prometheus 文本格式导出（`GET /metrics`）：

- `certsrv_handshakes_total{result}`：成功 / 失败 / 错代计数；
- `certsrv_handshake_duration_ms_*`：握手耗时直方图，桶边含 120 ms 红线；
- `certsrv_rotation_duration_ms_*`：切换耗时直方图；
- `certsrv_rotations_total`、`certsrv_retirements_total`：生命周期计数；
- `certsrv_generation_state{generation}`：1=active，2=retiring。

`GET /status` 返回各代际状态与精确卸载截止时间，便于运维确认共存窗口。

## 6. 并发与故障处理要点

- 写路径（`Rotate`/`retire`）共用互斥锁串行化，读路径无锁，锁内不做 I/O；
- 代际 ID 重复、空证书、停止后轮换均返回显式错误，HTTP 层映射为
  400/409/503，不会破坏当前快照；
- 叶子证书在入 manager 时统一解析缓存，避免握手热路径重复 `x509.ParseCertificate`；
- 优雅关闭先关 listener 停止新连接，再等待 handler 排空，最后取消退役定时器。
