#!/usr/bin/env python3
from __future__ import annotations

import argparse
import json
import sys
from datetime import datetime, timezone
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "src"))

from queue_handoff import (  # noqa: E402
    SimulationConfig,
    all_gates_passed,
    capacity_requirement,
    run_backlog_migration,
)


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        description="Run the million-record queue ownership handoff SLO gate."
    )
    parser.add_argument(
        "--output",
        default=str(ROOT / "artifacts" / "handoff-report.json"),
        help="JSON report path (default: artifacts/handoff-report.json)",
    )
    parser.add_argument(
        "--baseline-rate",
        type=float,
        default=2400.0,
        help="Reference baseline consumption rate in records/s.",
    )
    parser.add_argument(
        "--ratio",
        type=float,
        default=0.70,
        help="Allowed migration consumption ratio.",
    )
    return parser


def main() -> int:
    args = build_parser().parse_args()
    config = SimulationConfig(
        baseline_rate_per_second=args.baseline_rate,
        migration_rate_ratio=args.ratio,
    )
    report = run_backlog_migration(config)

    planned_capacity = capacity_requirement(
        total_records=config.total_records,
        deadline_seconds=720,
        migration_ratio=config.migration_rate_ratio,
        shard_count=config.shard_count,
        max_switch_seconds=report.max_switch_window_seconds,
        processing_tail_seconds=1.5,
    )
    worst_case_capacity = capacity_requirement(
        total_records=config.total_records,
        deadline_seconds=720,
        migration_ratio=config.migration_rate_ratio,
        shard_count=config.shard_count,
        max_switch_seconds=30.0,
        processing_tail_seconds=2.0,
    )
    capacity_gate = (
        worst_case_capacity.required_baseline_rate
        <= config.baseline_rate_per_second
    )
    report.gates["conservative_capacity_for_30s_switch"] = capacity_gate

    payload = report.to_dict()
    payload["generated_at_utc"] = datetime.now(timezone.utc).isoformat()
    payload["capacity_planning"] = {
        "required_average_rate": planned_capacity.required_average_migration_rate,
        "planned_required_baseline_rate": planned_capacity.required_baseline_rate,
        "worst_case_30s_required_baseline_rate": worst_case_capacity.required_baseline_rate,
        "capacity_gate_passed": capacity_gate,
    }

    output_path = Path(args.output)
    output_path.parent.mkdir(parents=True, exist_ok=True)
    output_path.write_text(
        json.dumps(payload, ensure_ascii=False, indent=2) + "\n",
        encoding="utf-8",
    )

    print("Queue ownership handoff gate")
    print(f"  records                     : {report.total_records:,}")
    print(f"  side effects                : {report.side_effects:,}")
    print(f"  drain time                  : {report.drain_time_seconds:.2f}s (budget 720s)")
    print(f"  max switch window           : {report.max_switch_window_seconds:.2f}s (budget 30s)")
    print(f"  migration rate              : {report.configured_migration_rate_per_second:.0f} rec/s "
          f"({config.migration_rate_ratio:.0%} of {config.baseline_rate_per_second:.0f})")
    print(f"  unacked leases migrated     : {report.leases_migrated:,}")
    print(f"  duplicate process calls     : {report.duplicate_process_calls}")
    print(f"  lost records                : {report.lost_records}")
    print(f"  worst-case baseline needed  : {worst_case_capacity.required_baseline_rate:.1f} rec/s")
    print(f"  report                      : {output_path}")

    if all_gates_passed(report.gates) and capacity_gate:
        print("RESULT: PASS")
        return 0

    print("RESULT: FAIL")
    for name, passed in report.gates.items():
        if not passed:
            print(f"  failed gate: {name}")
    return 1


if __name__ == "__main__":
    raise SystemExit(main())
