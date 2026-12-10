# 双目标切换门禁工具

`verify_manifest.py` 是备份目标双链路切换的自动化门禁，仅依赖 Python 3 标准库。

## 恢复点对账（R1/R2/R3）

```bash
python3 tools/verify_manifest.py verify-manifest \
  --a examples/manifest-a.jsonl \
  --b examples/manifest-b.jsonl
```

按 `rp_id` 全外连接两侧清单，逐行检查：

- 两侧是否都存在（缺失报 `MISSING`）
- `size_bytes`、`checksum_algo`、`checksum`、`expire_at` 是否一致（不一致报 `CORRUPT`）
- 两侧 `verify` 是否均为 `PASS`（否则报 `UNVERIFIED`）
- RP 总数是否守恒（A 数 = B 数 = 逻辑清单数）

全部恢复点达到 `DUAL_VERIFIED` 且覆盖率 100% 时退出码为 0；任何问题退出码为 1，切换编排器应据此阻断切换。

## 策略保持检查（R8/R9）

```bash
python3 tools/verify_manifest.py check-policy \
  --baseline examples/policy.base.json \
  --candidate examples/policy.compliant.json
```

递归比对保留周期与校验等级：数值型字段不得低于基线，布尔/字符串字段不得变弱，缺字段同样阻断。退出码 1 即检测到降级性变更。

## CI / 编排器集成

```bash
python3 tools/verify_manifest.py verify-manifest --a "$A_EXPORT" --b "$B_EXPORT" \
  && python3 tools/verify_manifest.py check-policy \
       --baseline "$POLICY_BASE" --candidate "$POLICY_NEW"
```

两条命令均通过（退出码 0）才允许进入 30 秒切换流程；建议在每个备份周期结束后定时执行，并将报告归档作为验收与审计依据。
