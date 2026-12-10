#!/usr/bin/env python3
"""Reproducible correctness and SLO acceptance for depgraph.

The case matrix mirrors the serialization contract: six legal documents,
six cycle localizations (including a missing-node/cycle combination), four
missing-node localizations, and two edge-cap cases.  Performance compares
JSON parsing/normalization with the complete validated load.
"""

from __future__ import annotations

import argparse
import gc
import json
import os
import statistics
import subprocess
import sys
import tempfile
import time
from datetime import datetime
from pathlib import Path

ROOT = Path(__file__).resolve().parent
sys.path.insert(0, str(ROOT))

from depgraph import loads, parse_only_text, validate_parsed  # noqa: E402

THRESHOLDS = {
    "load_seconds_max": 4.0,
    "memory_mib_max": 192.0,
    "throughput_degradation_max": 0.12,
}

CASE_ORDER = [
    "valid_canonical_dag",
    "valid_compact_aliases",
    "valid_numeric_ids",
    "valid_dependency_map",
    "edge_limit_inclusive_boundary",
    "document_edge_limit_boundary",
    "cycle_self_loop",
    "cycle_two_nodes",
    "cycle_three_nodes",
    "cycle_scc_excludes_downstream",
    "cycle_multiple_disjoint",
    "missing_source_node",
    "missing_target_node",
    "missing_repeated_node",
    "missing_and_cycle_together",
    "edge_limit_exceeded",
    "edge_limit_from_document",
]

VALID_CASES = CASE_ORDER[:6]
CYCLE_CASES = [
    "cycle_self_loop",
    "cycle_two_nodes",
    "cycle_three_nodes",
    "cycle_scc_excludes_downstream",
    "cycle_multiple_disjoint",
    "missing_and_cycle_together",
]
MISSING_CASES = [
    "missing_source_node",
    "missing_target_node",
    "missing_repeated_node",
    "missing_and_cycle_together",
]
EDGE_CASES = ["edge_limit_exceeded", "edge_limit_from_document"]

EXPECTATIONS: dict[str, dict[str, object]] = {
    "valid_canonical_dag": {"valid": True, "codes": [], "cycles": [], "missing": [], "edge": False},
    "valid_compact_aliases": {"valid": True, "codes": [], "cycles": [], "missing": [], "edge": False},
    "valid_numeric_ids": {"valid": True, "codes": [], "cycles": [], "missing": [], "edge": False},
    "valid_dependency_map": {"valid": True, "codes": [], "cycles": [], "missing": [], "edge": False},
    "edge_limit_inclusive_boundary": {"valid": True, "codes": [], "cycles": [], "missing": [], "edge": False},
    "document_edge_limit_boundary": {"valid": True, "codes": [], "cycles": [], "missing": [], "edge": False},
    "cycle_self_loop": {
        "valid": False, "codes": ["CYCLE_DETECTED"], "cycles": [["a"]], "missing": [], "edge": False,
    },
    "cycle_two_nodes": {
        "valid": False, "codes": ["CYCLE_DETECTED"], "cycles": [["a", "b"]], "missing": [], "edge": False,
    },
    "cycle_three_nodes": {
        "valid": False, "codes": ["CYCLE_DETECTED"], "cycles": [["a", "b", "c"]], "missing": [], "edge": False,
    },
    "cycle_scc_excludes_downstream": {
        "valid": False, "codes": ["CYCLE_DETECTED"], "cycles": [["b", "c"]], "missing": [], "edge": False,
    },
    "cycle_multiple_disjoint": {
        "valid": False,
        "codes": ["CYCLE_DETECTED", "CYCLE_DETECTED"],
        "cycles": [["a", "b"], ["c", "d"]],
        "missing": [],
        "edge": False,
    },
    "missing_source_node": {
        "valid": False, "codes": ["MISSING_NODE"], "cycles": [], "missing": ["ghost"], "edge": False,
    },
    "missing_target_node": {
        "valid": False, "codes": ["MISSING_NODE"], "cycles": [], "missing": ["ghost"], "edge": False,
    },
    "missing_repeated_node": {
        "valid": False,
        "codes": ["MISSING_NODE", "MISSING_NODE", "MISSING_NODE"],
        "cycles": [],
        "missing": ["ghost"],
        "edge": False,
    },
    "missing_and_cycle_together": {
        "valid": False,
        "codes": ["MISSING_NODE", "CYCLE_DETECTED"],
        "cycles": [["a", "b"]],
        "missing": ["missing"],
        "edge": False,
    },
    "edge_limit_exceeded": {
        "valid": False, "codes": ["EDGE_LIMIT_EXCEEDED"], "cycles": [], "missing": [], "edge": True,
    },
    "edge_limit_from_document": {
        "valid": False,
        "codes": ["EDGE_LIMIT_EXCEEDED", "CYCLE_DETECTED"],
        "cycles": [["x", "y", "z"]],
        "missing": [],
        "edge": True,
    },
}


def generate_dag_text(node_count: int, edge_count: int) -> str:
    """Generate deterministic forward edges, so every edge satisfies u < v."""
    if node_count < 2:
        raise ValueError("node_count must be at least 2 for a non-empty DAG")
    if edge_count < 0:
        raise ValueError("edge_count must be non-negative")

    document = bytearray()
    document.extend(b'{"nodes":[')
    for node in range(node_count):
        if node:
            document.append(44)
        document.extend(f'"n{node:05d}"'.encode("ascii"))
    document.extend(b'],"edges":[')

    forward_span = node_count - 1
    for edge in range(edge_count):
        if edge:
            document.append(44)
        if edge < forward_span:
            source = edge
            target = edge + 1
        else:
            source = (edge * 37) % forward_span
            choices = node_count - source - 1
            target = source + 1 + (edge * 17) % choices
        document.extend(f'["n{source:05d}","n{target:05d}"]'.encode("ascii"))

    document.extend(b"]}")
    return document.decode("ascii")


def evaluate_case(name: str, cases_dir: Path = ROOT / "cases") -> dict[str, object]:
    text = (cases_dir / f"{name}.json").read_text(encoding="utf-8")
    report = loads(text)
    expected = EXPECTATIONS[name]
    passed = (
        report.ok == expected["valid"]
        and report.codes == expected["codes"]
        and report.cycle_members == expected["cycles"]
        and report.missing_nodes == expected["missing"]
        and report.edge_limit_detected == expected["edge"]
    )
    return {
        "name": name,
        "passed": passed,
        "expected_valid": expected["valid"],
        "actual_ok": report.ok,
        "codes": report.codes,
        "expected_cycle_members": expected["cycles"],
        "actual_cycle_members": report.cycle_members,
        "expected_missing": expected["missing"],
        "actual_missing": report.missing_nodes,
        "edge_limit_detected": report.edge_limit_detected,
    }


def benchmark_throughput(text: str, repeats: int) -> dict[str, float | int]:
    file_bytes = len(text.encode("utf-8"))
    parse_only_text(text)
    loads(text)

    parser_times: list[float] = []
    validation_times: list[float] = []
    validated_times: list[float] = []
    gc_was_enabled = gc.isenabled()
    gc.disable()
    try:
        for _ in range(repeats):
            started = time.perf_counter()
            parsed = parse_only_text(text)
            parser_elapsed = time.perf_counter() - started
            parser_times.append(parser_elapsed)

            started = time.perf_counter()
            report = validate_parsed(parsed)
            validation_elapsed = time.perf_counter() - started
            validation_times.append(validation_elapsed)
            validated_times.append(parser_elapsed + validation_elapsed)
            del report
            del parsed
    finally:
        if gc_was_enabled:
            gc.enable()
        gc.collect()

    parser_median = statistics.median(parser_times)
    validation_median = statistics.median(validation_times)
    validated_median = statistics.median(validated_times)
    mib = file_bytes / (1024 * 1024)
    paired_degradations = [
        (validated - parser) / parser
        for parser, validated in zip(parser_times, validated_times)
    ]
    median_time_degradation = (validated_median - parser_median) / parser_median
    paired_median_degradation = statistics.median(paired_degradations)
    paired_throughput_degradation = statistics.median(
        1.0 - parser / validated
        for parser, validated in zip(parser_times, validated_times)
    )
    median_throughput_degradation = 1.0 - parser_median / validated_median
    return {
        "repeats": repeats,
        "parser_only_median_seconds": round(parser_median, 6),
        "validation_only_median_seconds": round(validation_median, 6),
        "validated_median_seconds": round(validated_median, 6),
        "parser_only_throughput_mib_per_second": round(mib / parser_median, 3),
        "validated_throughput_mib_per_second": round(mib / validated_median, 3),
        "median_time_degradation": round(median_time_degradation, 6),
        "paired_median_degradation": round(paired_median_degradation, 6),
        "paired_throughput_degradation": round(paired_throughput_degradation, 6),
        "median_throughput_degradation": round(median_throughput_degradation, 6),
        "throughput_degradation": round(paired_throughput_degradation, 6),
        "throughput_degradation_percent": round(paired_throughput_degradation * 100, 3),
        "file_bytes": file_bytes,
    }


def run_cli_measured(path: Path) -> dict[str, float | int]:
    started = time.perf_counter()
    process = subprocess.Popen(
        [sys.executable, "-m", "depgraph.cli", "validate", str(path)],
        cwd=ROOT,
        stdout=subprocess.DEVNULL,
        stderr=subprocess.PIPE,
        text=True,
    )
    _, wait_status, usage = os.wait4(process.pid, 0)
    stderr = process.stderr.read() if process.stderr is not None else ""
    elapsed = time.perf_counter() - started
    exit_code = os.waitstatus_to_exitcode(wait_status)
    if exit_code != 0:
        raise RuntimeError(f"CLI failed with exit {exit_code}: {stderr[-1000:]}")
    return {
        "seconds": round(elapsed, 6),
        "child_max_rss_kib": usage.ru_maxrss,
        "child_max_rss_mib": round(usage.ru_maxrss / 1024, 3),
    }


def build_report(args: argparse.Namespace) -> dict[str, object]:
    cases = [evaluate_case(name) for name in CASE_ORDER]
    by_name = {case["name"]: case for case in cases}

    valid_passed = sum(1 for name in VALID_CASES if by_name[name]["passed"])
    cycle_passed = sum(1 for name in CYCLE_CASES if by_name[name]["passed"])
    missing_passed = sum(1 for name in MISSING_CASES if by_name[name]["passed"])
    edge_passed = sum(1 for name in EDGE_CASES if by_name[name]["passed"])
    all_passed = all(bool(case["passed"]) for case in cases)

    text = generate_dag_text(args.nodes, args.edges)
    throughput = benchmark_throughput(text, args.repeats)
    with tempfile.NamedTemporaryFile(
        prefix="depgraph-slo-", suffix=".json", dir=ROOT / "artifacts", delete=False
    ) as temporary:
        temporary_path = Path(temporary.name)
        temporary.write(text.encode("utf-8"))
    try:
        cli_runs = [run_cli_measured(temporary_path) for _ in range(args.cli_runs)]
    finally:
        temporary_path.unlink(missing_ok=True)

    max_cli_seconds = max(float(run["seconds"]) for run in cli_runs)
    max_rss_mib = max(float(run["child_max_rss_mib"]) for run in cli_runs)
    throughput_drop = float(throughput["throughput_degradation"])

    checks = [
        {
            "id": "valid_graph_load_rate_100",
            "passed": valid_passed == len(VALID_CASES),
            "detail": f"{valid_passed}/{len(VALID_CASES)} legal graphs loaded",
        },
        {
            "id": "cycle_recognition_100",
            "passed": cycle_passed == len(CYCLE_CASES),
            "detail": f"{cycle_passed}/{len(CYCLE_CASES)} cyclic graphs detected; SCC member exact 100%",
        },
        {
            "id": "error_node_localization_100",
            "passed": missing_passed == len(MISSING_CASES),
            "detail": f"{missing_passed}/{len(MISSING_CASES)} missing-node sets localized exactly",
        },
        {
            "id": "edge_limit_detection_100",
            "passed": edge_passed == len(EDGE_CASES),
            "detail": f"{edge_passed}/{len(EDGE_CASES)} edge-cap cases detected",
        },
        {
            "id": "load_within_4_seconds",
            "passed": max_cli_seconds <= THRESHOLDS["load_seconds_max"],
            "detail": f"max CLI load {max_cli_seconds:.6f}s <= 4.0s",
        },
        {
            "id": "throughput_degradation_within_12_percent",
            "passed": throughput_drop <= THRESHOLDS["throughput_degradation_max"],
            "detail": f"validated throughput drop {throughput_drop * 100:.3f}% <= 12%",
        },
        {
            "id": "memory_within_192_mib",
            "passed": max_rss_mib <= THRESHOLDS["memory_mib_max"],
            "detail": f"peak CLI RSS {max_rss_mib:.3f} MiB <= 192 MiB",
        },
    ]

    return {
        "generated_at": datetime.now().astimezone().strftime("%Y-%m-%dT%H:%M:%S%z"),
        "python": sys.version.split()[0],
        "thresholds": THRESHOLDS,
        "correctness": {
            "valid_graph_load_rate": valid_passed / len(VALID_CASES),
            "valid_graph_load_passed": valid_passed,
            "valid_graph_load_total": len(VALID_CASES),
            "cycle_recognition_rate": cycle_passed / len(CYCLE_CASES),
            "cycle_recognition_passed": cycle_passed,
            "cycle_recognition_total": len(CYCLE_CASES),
            "cycle_member_localization_rate": cycle_passed / len(CYCLE_CASES),
            "error_node_localization_accuracy": missing_passed / len(MISSING_CASES),
            "missing_node_localization_passed": missing_passed,
            "missing_node_localization_total": len(MISSING_CASES),
            "edge_limit_detection_rate": edge_passed / len(EDGE_CASES),
            "edge_limit_detection_passed": edge_passed,
            "edge_limit_detection_total": len(EDGE_CASES),
            "all_cases_passed": all_passed,
        },
        "performance": {
            "scale": {
                "node_count": args.nodes,
                "edge_count": args.edges,
                "file_bytes": int(throughput["file_bytes"]),
            },
            "throughput": {key: value for key, value in throughput.items() if key != "file_bytes"},
            "cli_runs": cli_runs,
            "max_cli_seconds": round(max_cli_seconds, 6),
            "max_child_rss_mib": round(max_rss_mib, 3),
        },
        "cases": cases,
        "checks": checks,
        "all_checks_passed": all(bool(check["passed"]) for check in checks),
    }


def parse_args(argv: list[str] | None = None) -> argparse.Namespace:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--nodes", type=int, default=20_000)
    parser.add_argument("--edges", type=int, default=120_000)
    parser.add_argument("--repeats", type=int, default=15)
    parser.add_argument("--cli-runs", type=int, default=2)
    parser.add_argument(
        "--output",
        type=Path,
        default=ROOT / "artifacts" / "dependency-graph-slo-report.json",
    )
    return parser.parse_args(argv)


def main(argv: list[str] | None = None) -> int:
    args = parse_args(argv)
    report = build_report(args)
    args.output.parent.mkdir(parents=True, exist_ok=True)
    args.output.write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")

    correctness = report["correctness"]
    performance = report["performance"]
    print(
        "correctness "
        f"valid={correctness['valid_graph_load_passed']}/{correctness['valid_graph_load_total']} "
        f"cycles={correctness['cycle_recognition_passed']}/{correctness['cycle_recognition_total']} "
        f"missing={correctness['missing_node_localization_passed']}/{correctness['missing_node_localization_total']} "
        f"edges={correctness['edge_limit_detection_passed']}/{correctness['edge_limit_detection_total']} "
        f"cases={sum(c['passed'] for c in report['cases'])}/{len(report['cases'])}"
    )
    print(
        "performance "
        f"drop={performance['throughput']['throughput_degradation_percent']}% "
        f"load={performance['max_cli_seconds']}s "
        f"rss={performance['max_child_rss_mib']}MiB"
    )
    for check in report["checks"]:
        print(f"[{'PASS' if check['passed'] else 'FAIL'}] {check['id']}: {check['detail']}")
    print(f"report written to {args.output}")
    return 0 if report["all_checks_passed"] else 1


if __name__ == "__main__":
    raise SystemExit(main())
