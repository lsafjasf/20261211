# 对象存储端点在线迁移

本仓库包含双端点上载、按对象固定版本读切换、20% 前台带宽预留的参考
实现，以及最终迁移证据门禁。

设计说明见 `docs/object-storage-endpoint-migration.md`。

```bash
python3 -m unittest discover -s tests -v
python3 tools/migration_gate.py --evidence examples/evidence.example.json
```
