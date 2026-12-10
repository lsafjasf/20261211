"""Run the deterministic migration SLO benchmark and write a report."""

from __future__ import annotations

import argparse
import gc
import json
import os
import time
from dataclasses import asdict
from pathlib import Path

from .affinity import SimulatedAffinity, allowed_cpus, measure_sched_cpu_ms
from .gates import all_passed, evaluate, metrics_dict
from .migrator import AffinityMigrator, MigrationConfig
from .model import CacheShard, ExecutionHub, HotUnit
from .sim import RunMetrics, Scenario, read_vm_rss_bytes, run_scenario

MIB = 1024 * 1024


def _summary(metrics: RunMetrics) -> dict:
    data = asdict(metrics)
    data.pop("latencies_ms", None)
    data["rss_growth_bytes"] = metrics.rss_growth_bytes
    data["success_ratio"] = metrics.success_ratio
    return data


def rss_cycles(units: int = 8, cycles_per_unit: int = 250) -> dict:
    """Exercise the migration ledger beyond its bounded capacity."""

    cpus = sorted(allowed_cpus() or {0})
    hub_units = [
        HotUnit(
            f"rss-unit-{index:02d}",
            frozenset({cpus[index % len(cpus)]}),
            CacheShard(
                f"rss-cache-{index:02d}",
                f"rss-unit-{index:02d}",
                f"rss-token-{index:02d}",
                entries={f"key{k}": k for k in range(16)},
            ),
        )
        for index in range(units)
    ]
    hub = ExecutionHub(hub_units)
    hub.bind_sessions_balanced(16)
    migrator = AffinityMigrator(
        hub,
        SimulatedAffinity(frozenset(cpus)),
        MigrationConfig(result_capacity=128),
        clock=time.monotonic,
    )
    for _ in range(units):
        migrator.process(0.0)
    gc.collect()
    before = read_vm_rss_bytes()
    now = 0.0
    for _ in range(cycles_per_unit):
        now += 0.001
        for unit in hub_units:
            migrator.request(
                unit.unit_id,
                frozenset({cpus[(cpus.index(next(iter(unit.cpu_mask))) + 1) % len(cpus)]}),
                requested_at=now,
            )
        migrator.process(now)
    gc.collect()
    after = read_vm_rss_bytes()
    return {
        "cycles": units * cycles_per_unit,
        "rss_before_bytes": before,
        "rss_after_bytes": after,
        "growth_bytes": max(0, after - before),
        "migrations_requested": migrator.stats.requested,
        "migrations_succeeded": migrator.stats.succeeded,
        "identity_mismatches": migrator.stats.identity_mismatches,
    }


def build_report(quick: bool = False) -> dict:
    scenario = Scenario(
        duration_s=30.0 if quick else 120.0,
        rate_per_s=1000.0,
        units=8,
        migration_interval_s=5.0 if quick else 10.0,
        seed=20261211,
    )
    cpus = sorted(allowed_cpus() or {0})
    permitted = frozenset(cpus)
    measured_sched = measure_sched_cpu_ms()
    config = MigrationConfig(
        handoff_cpu_ms=0.5 + (measured_sched or 0.05),
        result_capacity=128,
    )
    baseline = run_scenario(scenario, with_migrations=False, permitted=permitted)
    migration = run_scenario(
        scenario, with_migrations=True, permitted=permitted, config=config)
    gates = evaluate(baseline, migration)
    stress = rss_cycles()
    report = {
        "generated_at": time.time(),
        "quick": quick,
        "scenario": asdict(scenario),
        "affinity_backend": "linux-sched" if measured_sched else "simulated",
        "sched_setaffinity_cpu_ms": measured_sched,
        "migration_config": asdict(config),
        "baseline": _summary(baseline),
        "migration": _summary(migration),
        "rss_stress": stress,
        "gate_metrics": metrics_dict(baseline, migration),
        "gates": [asdict(gate) for gate in gates],
        "passed": all_passed(gates),
    }
    return report


def print_report(report: dict) -> None:
    base = report["baseline"]
    mig = report["migration"]
    print(f"{'metric':<26}{'baseline':>14}{'migration':>14}")
    print(f"{'requests':<26}{base['requests']:>14}{mig['requests']:>14}")
    print(f"{'p50 ms':<26}{base['p50_ms']:>14.2f}{mig['p50_ms']:>14.2f}")
    print(f"{'p99 ms':<26}{base['p99_ms']:>14.2f}{mig['p99_ms']:>14.2f}")
    print(f"{'request CPU ms':<26}{base['request_cpu_ms']:>14.1f}"
          f"{mig['request_cpu_ms']:>14.1f}")
    print(f"{'migrations':<26}{'-':>14}{mig['migrations_succeeded']:>14}")
    print(f"{'max deferral s':<26}{'-':>14}{mig['max_defer_s']:>14.3f}")
    print(f"{'RSS growth MiB':<26}{base['rss_growth_bytes'] / MIB:>14.2f}"
          f"{mig['rss_growth_bytes'] / MIB:>14.2f}")
    print()
    for gate in report["gates"]:
        status = "PASS" if gate["passed"] else "FAIL"
        print(f"[{status}] {gate['name']}: target {gate['target']}, "
              f"observed {gate['observed']}")
    stress = report["rss_stress"]
    print(f"[info] ledger stress {stress['cycles']} migrations, "
          f"RSS growth {stress['growth_bytes'] / MIB:.2f} MiB, "
          f"success {stress['migrations_succeeded']}/{stress['migrations_requested']}")
    print(f"\nRESULT: {'PASS' if report['passed'] else 'FAIL'}")


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--quick", action="store_true",
                        help="short 30 s replay used by tests")
    parser.add_argument("--output", default="artifacts/affinity-migration-report.json")
    args = parser.parse_args(argv)
    report = build_report(quick=args.quick)
    output = Path(args.output)
    output.parent.mkdir(parents=True, exist_ok=True)
    output.write_text(json.dumps(report, indent=2, ensure_ascii=False) + "\n")
    print_report(report)
    print(f"report written to {output}")
    return 0 if report["passed"] else 1


if __name__ == "__main__":
    raise SystemExit(main())
