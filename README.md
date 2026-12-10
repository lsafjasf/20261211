# 双版本载荷契约协商

本仓库交付一个纯 Python 标准库实现的双版本载荷契约协商参考系统，并用并发压测
和负向契约测试验证以下目标：

- 上下游同时升级时，通过 Hello/Accept 协商最高公共契约版本（V1/V2）。
- 默认 36 个并发会话、1680 条交替负载记录中，字段缺失、类型下降、未知扩展
  丢弃和版本错配均为 `0`。
- 默认并发下协商通常在几十毫秒内完成，远低于 20 秒上限。
- V1 旧消费端保留 600 秒（10 分钟）共存窗口，边界探针通过。
- 按业务载荷 canonical 字节计量，V2/V1 最大比率约 `1.081`（增幅约 8.1%），低于 `1.15`（+15%）预算。
- 每个会话的协商版本不可变；每条记录只按该版本解码，错版和错会话都会被拒绝。

完整设计见 `DESIGN.md`，机器可读证据见
`artifacts/contract-negotiation-report.json`（运行校验后生成/刷新）。

## 运行

```bash
python3 -m unittest discover -s tests -v
python3 run_demo.py
python3 validate_slo.py
```

自定义并发规模：

```bash
python3 validate_slo.py \
  --routes 24 --records 200 \
  --alternating-sessions 48 --alternating-records 24 \
  --output artifacts/contract-negotiation-report.json
```

`validate_slo.py` 退出码为 `0` 表示全部 SLO 门禁通过，非 `0` 表示有检查失败。

## 代码结构

- `contract_negotiation/protocol.py`：V1/V2 schema、严格类型、canonical JSON、帧编解码。
- `contract_negotiation/session.py`：版本协商握手和会话级版本钉住。
- `contract_negotiation/transport.py`：线程安全内存字节传输。
- `contract_negotiation/coexistence.py`：旧版本 10 分钟共存策略。
- `contract_negotiation/workload.py`：并发交替负载与指标汇总。
- `contract_negotiation/validation.py`：SLO 检查和 JSON 报告。
- `tests/`：契约、并发、CLI 回归测试。
