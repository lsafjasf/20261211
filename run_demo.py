#!/usr/bin/env python3
"""Small interactive-style demo of dual-version contract negotiation.

Run:
    python3 run_demo.py
"""

from __future__ import annotations

import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent
if str(ROOT) not in sys.path:
    sys.path.insert(0, str(ROOT))

from contract_negotiation import WorkloadConfig, run_workload
from contract_negotiation.workload import summarize_workload


def main() -> int:
    config = WorkloadConfig(
        routes=2,
        records_per_route=12,
        alternating_sessions=4,
        records_per_alternating_session=6,
    )
    report = run_workload(config)
    summary = summarize_workload(report)

    print("Dual-version contract negotiation demo")
    print("-" * 44)
    for negotiation in summary["negotiations"]:
        print(
            f"{negotiation['route_id']:<38} -> V{negotiation['negotiated_version']} "
            f"({negotiation['negotiation_seconds'] * 1000:.3f} ms)"
        )

    totals = summary["totals"]
    print("-" * 44)
    print(f"records: {totals['sent_records']} sent, {totals['valid_records']} valid")
    print(
        "zero violations: "
        f"missing={totals['missing_field_violations']}, "
        f"type={totals['type_downgrade_violations']}, "
        f"extensions_dropped={totals['unknown_extension_drops']}"
    )
    print(
        f"max V2/V1 size ratio: {summary['payload_size']['max_ratio']:.4f} "
        "(budget 1.15)"
    )
    print(f"overall: {'PASS' if summary['passed'] else 'FAIL'}")
    return 0 if summary["passed"] else 1


if __name__ == "__main__":
    raise SystemExit(main())
