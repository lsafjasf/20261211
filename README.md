# 20261211

Repository initialized for 20261211.

## 聚合结果表在线集群换代方案

设计文档：[`docs/design/online-cluster-cutover.md`](docs/design/online-cluster-cutover.md)

覆盖回填、查询、切换并行进行的端到端设计，满足：查询零差异、数据滞后 ≤ 30s、切换 ≤ 15s、
额外存储 ≤ 20%、查询吞吐下降 ≤ 15%，且未完成回填的窗口不被报告为完整结果。
