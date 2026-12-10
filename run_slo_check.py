#!/usr/bin/env python3
"""Run the deterministic LockGuard SLO campaign and write a JSON report.

Examples:
    python3 run_slo_check.py
    python3 run_slo_check.py --quick
    python3 run_slo_check.py --report artifacts/custom-report.json
"""

from __future__ import annotations

import argparse
import json
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent
if str(ROOT) not in sys.path:
    sys.path.insert(0, str(ROOT))

from sim.evaluate import all_checks_passed, run_detection_campaign, write_report


def parse_args() -> argparse.Namespace:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--report",
        default=str(ROOT / "artifacts" / "lockguard-report.json"),
        help="JSON report output path.",
    )
    parser.add_argument("--repeat", type=int, default=80, help="Repeated-contention scenarios.")
    parser.add_argument("--single", type=int, default=40, help="Single long-hold SLO scenarios.")
    parser.add_argument("--healthy", type=int, default=48, help="Healthy control scenarios.")
    parser.add_argument("--baseline", type=int, default=24, help="No-isolation comparisons.")
    parser.add_argument(
        "--quick",
        action="store_true",
        help="Use a smaller but still threshold-covering campaign.",
    )
    return parser.parse_args()


def main() -> int:
    args = parse_args()
    if args.quick:
        args.repeat = 24
        args.single = 12
        args.healthy = 16
        args.baseline = 8

    report = run_detection_campaign(
        repeat_count=args.repeat,
        single_count=args.single,
        healthy_count=args.healthy,
        baseline_compare_count=args.baseline,
    )
    report_path = write_report(report, args.report)

    metrics = report["metrics"]
    print("LockGuard campaign summary")
    print(
        f"  scenarios: {report['counts']['fault_total']} fault + "
        f"{report['counts']['healthy_controls']} healthy controls"
    )
    print(f"  recall: {metrics['recall']:.2%} "
          f"({metrics['correct']}/{report['counts']['fault_total']})")
    print(f"  wrong attribution: {metrics['wrong_attribution']}; "
          f"healthy false positives: {metrics['healthy_false_positives']}")
    print(f"  activation max/p95: {metrics['activation_delay_max_ms']} ms / "
          f"{metrics['activation_delay_p95_ms']} ms")
    print(f"  healthy protected p99 max/median: "
          f"{metrics['healthy_protected_p99_max_ms']} ms / "
          f"{metrics['healthy_protected_p99_median_ms']} ms")
    print(f"  isolated delay max: {metrics['isolated_delay_max_ms']} ms "
          "(budget 200 ms)")
    print(f"  baseline contention p99 max/median: "
          f"{metrics['baseline_contention_p99_max_ms']} ms / "
          f"{metrics['baseline_contention_p99_median_ms']} ms")
    print("\nGate checks:")
    for check in report["checks"]:
        print(f"  [{'PASS' if check['ok'] else 'FAIL'}] {check['name']}: {check['detail']}")
    print(f"\nReport: {report_path}")
    return 0 if all_checks_passed(report) else 1


if __name__ == "__main__":
    raise SystemExit(main())
