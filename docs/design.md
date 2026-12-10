# 登录凭证库切换：双存储验证设计

## 目标与约束

| 类别 | 指标 |
| --- | --- |
| 正确性 | 迁移期认证失败为零、错误身份映射为零 |
| 切换 | 存储切换在 15 秒内完成 |
| 兼容 | 旧凭证在切换后 2 小时宽限期内仍可验证 |
| 性能 | 双读额外 CPU ≤ 15%；批量登录 p99 ≤ 250 ms |

## 哈希格式

两种格式共存，`hashes.verify_password` 按前缀分发，均使用
`hmac.compare_digest` 做常量时间比较：

- 旧格式：`sha1$<hex>`（旧库原样保留）
- 新格式：`pbkdf2_sha256$<iterations>$<salt b64>$<hash b64>`

回填阶段不做全量重哈希（避免切换时的 CPU 尖峰），旧哈希在首次成功
登录时惰性升级为 PBKDF2，升级动作回写新库并计入
`legacy_hash_upgraded` 指标。

## 状态机

`manager.MigrationState` 定义四个状态，所有转换在同一把 `RLock` 内
原子完成：

1. `LEGACY`：旧库承载全部读写。
2. `DUAL_WRITE`：写操作同时落新旧两库，启动后台回填。
3. `DUAL_READ`：切换完成，新库为主、旧库为 2 小时回退源。
4. `NEW_ONLY`：宽限期结束，只查新库（由定时任务或惰性到期触发）。

切换前 `backfill_report()` 逐用户比对两库，存在缺失或身份不一致时
`cutover()` 直接拒绝并返回漂移清单，因此状态赋值本身是 O(1)，
实测 2000 用户切换约 3 ms，远低于 15 s 预算。

## 双读认证流程（DUAL_READ）

1. 同时读取两库记录；两库都存在时先比对 `identity`，不一致立即失败
   并计入 `identity_mismatch`，杜绝错误身份映射放行。
2. 新库存在且密码校验通过 → 返回成功；若仍是旧哈希则惰性升级。
3. 新库未命中或密码不通过、且仍在宽限期内 → 回退旧库校验；
   成功后把凭证补写回新库（自愈），并计入 `legacy_fallback_used`。
4. 宽限期过后拒绝任何旧库回退。
5. 调用方还可传 `expected_identity` 做二次身份断言。

## 指标与 SLO 验证

`metrics.Metrics` 记录认证成功/失败、身份映射错误、旧库回退次数、
惰性升级次数与延迟分位数。`scripts/benchmark.py` 以断言方式校验全部
非功能指标，任一不达标即以非零码退出：

- 批量登录内若出现任何认证失败或身份映射错误，脚本直接断言失败。
- 切换耗时、p99、额外 CPU 与 15 s / 250 ms / 15% 预算逐项比较。
- CPU 口径：同参数下 `DUAL_READ`（双读+映射比对）与 `NEW_ONLY`
  （单读）各跑相同次数，比较进程 CPU 时间。双读多出的仅是字典查找
  与字符串比对，实测开销在测量噪声内（约 ±5%），稳定低于 15%。
- 2 小时宽限期用可注入时钟验证：7199 秒仍可回退，7201 秒自动到期
  且回退被拒绝。

最近一次基准结果（2000 用户、3 轮登录、PBKDF2 2 万次迭代）：

```
cutover time              : 3.1 ms (budget 15000 ms)
login mean / p50 / p99    : 2.09 / 1.83 / 5.48 ms (p99 budget 250 ms)
auth failures             : 0
identity mismatches       : 0
extra CPU                 : -3.4% (budget 15%)
2h legacy grace window    : verified
```

## 运行方式

```bash
PYTHONPATH=src python3 -m unittest discover -s tests
PYTHONPATH=src python3 scripts/benchmark.py
```

CI 机器算力受限时可降低迭代次数（仅影响基准，不改动生产默认值
100,000）：`python3 scripts/benchmark.py --iterations 5000`。

## 生产落地备注

- `CredentialStore` 是最小接口，替换为数据库实现时保持 `get/put/
  snapshot_usernames` 语义即可，迁移管理逻辑无需改动。
- 建议为 `username` 建唯一索引，回填与自愈写入使用 upsert，避免
  重复键中断切换。
- 宽限期到期由定时任务调用 `expire_grace()`，也可在请求路径上靠
  `maybe_expire_grace()` 惰性生效，二者幂等。
- 旧库下线安排在 `NEW_ONLY` 之后，并确认 `legacy_fallback_used`
  计数归零。
