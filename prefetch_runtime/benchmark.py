from __future__ import annotations

import argparse
import json
import sys
from datetime import datetime, timezone
from pathlib import Path
from typing import Any

from .engine import SimConfig, MessageConsumptionSimulation
from .gates import evaluate_benchmark_report


DEFAULT_OUTPUT = Path("reports/dynamic-prefetch-report.json")


def phase_duration_s(config: SimConfig, phase_name: str) -> float:
    phase = next((item for item in config.phases if item[0] == phase_name), None)
    if phase is None:
        return config.duration_ms / 1_000.0
    return (phase[2] - phase[1]) / 1_000.0


def run_scenario(name: str, **overrides: Any) -> dict[str, Any]:
    config = SimConfig(**overrides)
    simulation = MessageConsumptionSimulation(config)
    simulation.run()
    report = simulation.report()
    high_duration_s = phase_duration_s(config, "high")
    report["derived"] = {
        "high_phase_duration_s": high_duration_s,
        "high_throughput_per_s": report["high"]["completed"] / high_duration_s,
        "overall_throughput_per_s": report["overall"]["completed"] / (config.duration_ms / 1_000.0),
        "scenario": name,
    }
    return report


def run_benchmark(quick: bool = False) -> dict[str, Any]:
    load_rate = 1_200 if quick else 2_400
    common = {
        "duration_ms": 30_000,
        "seed": 20261211,
        "base_budget": 1_000,
        "ack_loss_probability": 0.00002,
    }

    adaptive_load = run_scenario(
        "adaptive_load",
        policy="adaptive",
        initial_backlog=0,
        input_rate_per_s=float(load_rate),
        **common,
    )
    static_load = run_scenario(
        "static_load",
        policy="static",
        initial_backlog=0,
        input_rate_per_s=float(load_rate),
        **common,
    )
    budget_stress = run_scenario(
        "budget_stress",
        policy="adaptive",
        initial_backlog=200_000,
        input_rate_per_s=0.0,
        ack_loss_probability=0.00001,
        base_budget=1_000,
        seed=20261211,
        duration_ms=30_000,
    )

    adaptive_tp = adaptive_load["derived"]["high_throughput_per_s"]
    static_tp = static_load["derived"]["high_throughput_per_s"]
    report: dict[str, Any] = {
        "schema": "dynamic-prefetch-benchmark/v1",
        "generated_at_utc": datetime.now(timezone.utc).isoformat(),
        "quick": quick,
        "workload": {
            "load_arrival_rate_per_s": load_rate,
            "phases_ms": [
                {"name": name, "start_ms": start, "end_ms": end,
                 "upstream_latency_range_ms": [low, high]}
                for name, start, end, (low, high) in SimConfig().phases
            ],
        },
        "scenarios": {
            "adaptive_load": adaptive_load,
            "static_load": static_load,
            "budget_stress": budget_stress,
        },
        "summary": {
            "adaptive_high_throughput_per_s": adaptive_tp,
            "static_high_throughput_per_s": static_tp,
            "throughput_ratio_adaptive_vs_static": adaptive_tp / static_tp if static_tp else 0.0,
        },
    }
    checks = evaluate_benchmark_report(report)
    report["checks"] = [check.__dict__ for check in checks]
    report["passed"] = all(check.ok for check in checks)
    return report


def print_report(report: dict[str, Any]) -> None:
    summary = report["summary"]
    adaptive = report["scenarios"]["adaptive_load"]
    stress = report["scenarios"]["budget_stress"]
    print("Dynamic prefetch benchmark")
    print(f"  load rate: {report['workload']['load_arrival_rate_per_s']:.0f} msg/s")
    print(f"  adaptive high p99: {adaptive['high']['delivery_p99_ms']:.1f} ms")
    print(f"  adaptive duplicate rate: {adaptive['overall']['duplicate_rate']:.6%}")
    print(f"  RSS peak across scenarios: "
          f"{max(c['actual'] for c in report['checks'] if c['name'] == 'rss_peak_bytes') / 1024 / 1024:.1f} MiB")
    print(f"  throughput ratio: {summary['throughput_ratio_adaptive_vs_static']:.4f}")
    print(f"  high target reduction: {stress['control']['target_reduction_vs_base']:.2%}")
    print(f"  settled unacked reduction: {stress['control']['high_settled_reduction_vs_normal']:.2%}")
    for check in report["checks"]:
        status = "PASS" if check["ok"] else "FAIL"
        actual = check["actual"]
        if isinstance(actual, float):
            actual_text = f"{actual:.6g}"
        else:
            actual_text = str(actual)
        print(f"[{status}] {check['name']}: actual={actual_text} limit={check['limit']}")
    print("GATE:", "PASS" if report["passed"] else "FAIL")


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Run dynamic prefetch SLO benchmark")
    parser.add_argument("--output", type=Path, default=DEFAULT_OUTPUT,
                        help="JSON report path (default: reports/dynamic-prefetch-report.json)")
    parser.add_argument("--quick", action="store_true", help="Use a smaller load rate for smoke runs")
    parser.add_argument("--no-write", action="store_true", help="Print report without writing JSON")
    args = parser.parse_args(argv)

    report = run_benchmark(quick=args.quick)
    print_report(report)
    if not args.no_write:
        args.output.parent.mkdir(parents=True, exist_ok=True)
        args.output.write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
        print(f"Report written: {args.output}")
    return 0 if report["passed"] else 1


if __name__ == "__main__":
    sys.exit(main())
