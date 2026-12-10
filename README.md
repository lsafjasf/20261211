# 20261211

Repository initialized for 20261211.

跨区域批任务状态在线迁移方案见 [DESIGN.md](DESIGN.md)。

可执行一致性/门禁模型：

```bash
python3 tools/migration_guard.py
python3 tools/migration_guard.py --metrics-file metrics.json
python3 -m unittest discover -s tests -v
```

`--metrics-file` 接受以下 JSON（也可包在 `{"metrics": {...}}` 中）：

```json
{
  "duplicate_executions": 0,
  "progress_regressions": 0,
  "view_mismatches": 0,
  "takeover_seconds": 2.663,
  "failback_success_ratio": 1.0,
  "bandwidth_ratio": 0.60,
  "temp_storage_ratio": 0.0138,
  "commit_latency_p99_ms": 286.0
}
```
