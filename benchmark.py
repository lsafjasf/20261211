#!/usr/bin/env python3
"""Run the LSM local convergence acceptance benchmark."""

from __future__ import annotations

import argparse
import sys

from lsm_convergence.benchmarking import render_console, run_benchmark, write_report
from lsm_convergence.model import DEFAULT_PLAN_ID
from lsm_convergence.scenario import ScenarioConfig


def parse_args(argv: list[str] | None = None) -> argparse.Namespace:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--keys", type=int, default=120_000)
    parser.add_argument("--conflicts-per-kind", type=int, default=256)
    parser.add_argument("--samples", type=int, default=5_000)
    parser.add_argument("--seed", type=int, default=20261211)
    parser.add_argument("--value-size", type=int, default=64)
    parser.add_argument("--batch-size", type=int, default=128)
    parser.add_argument("--benchmark-delay-seconds", type=float, default=0.0)
    parser.add_argument("--plan-id", default=DEFAULT_PLAN_ID)
    parser.add_argument(
        "--report",
        default="artifacts/lsm-convergence-report.json",
        help="JSON report output path",
    )
    return parser.parse_args(argv)


def main(argv: list[str] | None = None) -> int:
    args = parse_args(argv)
    config = ScenarioConfig(
        total_keys=args.keys,
        conflicts_per_kind=args.conflicts_per_kind,
        value_size=args.value_size,
        seed=args.seed,
        batch_size=args.batch_size,
    )
    report = run_benchmark(
        config,
        args.samples,
        args.benchmark_delay_seconds,
        args.plan_id,
    )
    write_report(report, args.report)
    print(render_console(report, args.report))
    return 0 if report["overall_passed"] else 1


if __name__ == "__main__":
    sys.exit(main())
