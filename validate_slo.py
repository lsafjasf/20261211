#!/usr/bin/env python3
"""Run the dual-version contract negotiation SLO gate.

Examples:
    python3 validate_slo.py
    python3 validate_slo.py --routes 24 --records 200 --alternating-sessions 48
    python3 validate_slo.py --output artifacts/custom-report.json

The default run is a fast in-process concurrency proof.  The 10-minute old
consumer window is verified with deterministic boundary probes; use the
library/API with a real clock for long-lived operational drills.
"""

from __future__ import annotations

import argparse
import json
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent
if str(ROOT) not in sys.path:
    sys.path.insert(0, str(ROOT))

from contract_negotiation.validation import run_validation  # noqa: E402
from contract_negotiation.workload import WorkloadConfig  # noqa: E402

DEFAULT_OUTPUT = ROOT / "artifacts" / "contract-negotiation-report.json"


def parse_args(argv: list[str] | None = None) -> argparse.Namespace:
    parser = argparse.ArgumentParser(
        description="Validate dual-version payload contract negotiation SLOs."
    )
    parser.add_argument("--routes", type=int, default=12, help="long-lived route count")
    parser.add_argument(
        "--records", type=int, default=100, help="records per long-lived route"
    )
    parser.add_argument(
        "--alternating-sessions",
        type=int,
        default=24,
        help="short alternating V1/V2 negotiation sessions",
    )
    parser.add_argument(
        "--alternating-records",
        type=int,
        default=20,
        help="records per alternating session",
    )
    parser.add_argument(
        "--output",
        type=Path,
        default=DEFAULT_OUTPUT,
        help="JSON report path (default: artifacts/contract-negotiation-report.json)",
    )
    parser.add_argument("--quiet", action="store_true", help="print only the final verdict")
    return parser.parse_args(argv)


def main(argv: list[str] | None = None) -> int:
    args = parse_args(argv)
    if args.routes < 1 or args.records < 1:
        print("routes and records must be positive", file=sys.stderr)
        return 2
    if args.alternating_sessions < 0 or args.alternating_records < 1:
        print("alternating counts are invalid", file=sys.stderr)
        return 2

    config = WorkloadConfig(
        routes=args.routes,
        records_per_route=args.records,
        alternating_sessions=args.alternating_sessions,
        records_per_alternating_session=args.alternating_records,
    )
    report = run_validation(config=config, output_path=args.output)

    workload_check = next(
        check for check in report["checks"] if check["id"] == "concurrent-workload"
    )
    summary = workload_check["metrics"]
    totals = summary["totals"]
    size = summary["payload_size"]

    if not args.quiet:
        print("Dual-version contract negotiation SLO validation")
        print(f"Report: {args.output}")
        for check in report["checks"]:
            status = "PASS" if check["passed"] else "FAIL"
            print(f"  [{status}] {check['id']}: {check['title']} ({check['duration_seconds']:.3f}s)")
            if not check["passed"]:
                print(f"         {check['error']}")

        print("\nTraffic evidence")
        print(f"  sessions/negotiations: {totals['negotiations']}")
        print(f"  records sent/received/valid: "
              f"{totals['sent_records']}/{totals['received_frames']}/{totals['valid_records']}")
        print(f"  max negotiation: {summary['max_negotiation_seconds'] * 1000:.3f} ms "
              f"(limit {summary['negotiation_deadline_seconds']:.0f} s)")
        print(f"  missing fields / type downgrades / extension drops: "
              f"{totals['missing_field_violations']}/"
              f"{totals['type_downgrade_violations']}/"
              f"{totals['unknown_extension_drops']}")
        print(f"  preserved unknown extension keys: {totals['unknown_extension_keys']}")
        print(f"  max V2/V1 payload ratio: {size['max_ratio']:.6f} "
              f"(budget {size['budget_ratio']:.2f})")
        print(f"  old-consumer coexistence: "
              f"{report['requirements']['legacy_coexistence_seconds'] / 60:.0f} minutes")

    print(f"\nOVERALL: {'PASS' if report['passed'] else 'FAIL'}")
    if not report["passed"] and args.quiet:
        print(json.dumps(report, ensure_ascii=False, indent=2))
    return 0 if report["passed"] else 1


if __name__ == "__main__":
    raise SystemExit(main())
