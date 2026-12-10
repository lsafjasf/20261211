# 20261211

Repository initialized for 20261211.

## Account-scoped database switchover

`DESIGN.md` defines an online switchover protocol with one migrating account at a
time: snapshot clone, change replay, a five-second frozen write buffer, and an
atomic route-generation flip.

Hard limits enforced by `account_migration/evaluate.py`:

- account write failure rate `< 0.01%`;
- cross-account reads `== 0`;
- switchover duration `<= 20 s`;
- maximum deferred write latency `<= 5 s`;
- transient storage `<= 25%` of the account's logical data size;
- active migrations `<= 1`.

Run the reference flow and gate:

```bash
python3 -m unittest discover -s tests -v
python3 run_demo.py --report-path artifacts/migration-report.json
python3 tools/migration_gate.py artifacts/migration-report.json
```

See `DESIGN.md` for the storage-accounting definition and rollback rules.
