from __future__ import annotations

import argparse
import json
import sys
from pathlib import Path

from .correctness import run_correctness_scenarios
from .cutover import simulate_global_cutover
from .latency import simulate_added_latency
from .migration import simulate_shard_wave


def run_gate() -> dict[str, object]:
    migration = simulate_shard_wave()
    cutover = simulate_global_cutover()
    latency = simulate_added_latency()
    correctness = run_correctness_scenarios()

    checks = {
        "migrate_100m_within_30min": migration.time_within_budget,
        "storage_extra_within_20pct": migration.storage_within_budget,
        "global_cutover_within_5s": cutover.passed,
        "added_latency_within_30ms": latency.passed,
        "zero_duplicate_physical_effects": (
            correctness.passed
            and correctness.duplicate_physical_effects == 0
        ),
        "successful_records_replayed": correctness.terminal_replays > 0,
    }

    return {
        "passed": all(checks.values()),
        "checks": checks,
        "requirements": {
            "keys": 100_000_000,
            "migration_budget_seconds": 1_800,
            "cutover_budget_ms": 5_000,
            "added_latency_budget_ms": 30,
            "storage_overhead_budget_ratio": 0.20,
            "duplicate_side_effects": 0,
        },
        "migration": migration.as_dict(),
        "cutover": cutover.as_dict(),
        "latency": latency.as_dict(),
        "correctness": correctness.as_dict(),
    }


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Idempotency migration SLO gate")
    parser.add_argument(
        "--output",
        type=Path,
        default=None,
        help="Write the JSON report to this path in addition to stdout.",
    )
    args = parser.parse_args(argv)
    report = run_gate()
    rendered = json.dumps(report, indent=2, ensure_ascii=False, sort_keys=False)
    print(rendered)
    if args.output is not None:
        args.output.parent.mkdir(parents=True, exist_ok=True)
        args.output.write_text(rendered + "\n", encoding="utf-8")
    return 0 if report["passed"] else 1


if __name__ == "__main__":
    sys.exit(main())
