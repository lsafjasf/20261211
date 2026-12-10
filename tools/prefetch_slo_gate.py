#!/usr/bin/env python3
"""Dynamic prefetch runtime SLO gate.

Input modes:
  --report PATH        Evaluate a report produced by
                       ``python -m prefetch_runtime.benchmark``.
  --metrics-json PATH  Evaluate a flat JSON mapping with keys such as
                       delivery_p99_ms, rss_bytes, duplicate_delivery_rate,
                       throughput_ratio_vs_baseline and high_unacked_reduction.
  --metrics-url URL    Scrape Prometheus text exposition and map common names.
  --pid PID            Read RSS from /proc/<pid>/status.

Thresholds match the task contract:
  high-latency unacked reduction >= 70%, delivery p99 <= 120 ms,
  RSS <= 384 MiB, throughput retention >= 90%, duplicate rate < 0.01%.

Exit code is 0 only when every applicable check passes.
"""

from __future__ import annotations

import argparse
import json
import re
import sys
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
if str(ROOT) not in sys.path:
    sys.path.insert(0, str(ROOT))

from prefetch_runtime.gates import evaluate_benchmark_report, evaluate_metrics  # noqa: E402


METRIC_RE = re.compile(
    r"^([a-zA-Z_:][a-zA-Z0-9_:]*)(?:\{[^}]*\})?\s+([0-9.eE+-]+)(?:\s+.*)?$"
)


def parse_prometheus(text: str) -> dict[str, float]:
    metrics: dict[str, float] = {}
    for line in text.splitlines():
        if not line or line.startswith("#"):
            continue
        match = METRIC_RE.match(line.strip())
        if match:
            metrics[match.group(1)] = float(match.group(2))
    return metrics


def metrics_from_url(url: str) -> dict[str, float]:
    with urllib.request.urlopen(url, timeout=5) as response:  # noqa: S310
        raw = response.read().decode("utf-8")
    prom = parse_prometheus(raw)
    result: dict[str, float] = {}
    p99_ms = prom.get("message_delivery_p99_ms")
    if p99_ms is None:
        p99_seconds = prom.get("message_delivery_duration_p99_seconds")
        if p99_seconds is not None:
            p99_ms = p99_seconds * 1_000.0
    if p99_ms is not None:
        result["delivery_p99_ms"] = p99_ms
    if "process_resident_memory_bytes" in prom:
        result["rss_bytes"] = int(prom["process_resident_memory_bytes"])
    for source, target in (
        ("message_duplicate_delivery_rate", "duplicate_delivery_rate"),
        ("prefetch_throughput_ratio_vs_baseline", "throughput_ratio_vs_baseline"),
        ("prefetch_unacked_reduction", "high_unacked_reduction"),
    ):
        if source in prom:
            result[target] = prom[source]
    return result


def rss_for_pid(pid: int) -> int:
    with open(f"/proc/{pid}/status", "r", encoding="ascii") as handle:
        for line in handle:
            if line.startswith("VmRSS:"):
                return int(line.split()[1]) * 1024
    raise RuntimeError(f"VmRSS not found for PID {pid}")


def print_checks(checks) -> bool:
    all_ok = True
    for check in checks:
        status = "PASS" if check.ok else "FAIL"
        all_ok = all_ok and check.ok
        actual = check.actual
        if isinstance(actual, float):
            actual_text = f"{actual:.6g}"
        else:
            actual_text = str(actual)
        print(f"[{status}] {check.name}: actual={actual_text} limit={check.limit}")
        print(f"       {check.detail}")
    print("GATE:", "PASS" if all_ok else "FAIL")
    return all_ok


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__,
                                     formatter_class=argparse.RawDescriptionHelpFormatter)
    source = parser.add_mutually_exclusive_group(required=True)
    source.add_argument("--report", type=Path, help="Benchmark JSON report")
    source.add_argument("--metrics-json", type=Path, help="Flat metrics JSON")
    source.add_argument("--metrics-url", help="Prometheus /metrics URL")
    source.add_argument("--pid", type=int, help="Process PID for local RSS sampling")
    args = parser.parse_args(argv)

    if args.report is not None:
        report = json.loads(args.report.read_text(encoding="utf-8"))
        checks = evaluate_benchmark_report(report)
        return 0 if print_checks(checks) else 1

    if args.metrics_json is not None:
        metrics = json.loads(args.metrics_json.read_text(encoding="utf-8"))
    elif args.metrics_url is not None:
        metrics = metrics_from_url(args.metrics_url)
    else:
        metrics = {"rss_bytes": rss_for_pid(args.pid)}

    checks = evaluate_metrics(metrics)
    return 0 if print_checks(checks) else 1


if __name__ == "__main__":
    sys.exit(main())
