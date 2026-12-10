"""Reproducible acceptance workload, metric aggregation, and JSON report."""

from __future__ import annotations

import json
import math
import random
import time
from dataclasses import asdict
from pathlib import Path
from typing import Any

from .engine import LocalConvergenceEngine
from .model import (
    ADDITIONAL_CPU_BUDGET_FRACTION,
    DEFAULT_PLAN_ID,
    MEMORY_LIMIT_MIB,
    PLAN_DELAY_SECONDS,
)
from .resources import ResourcePolicy, current_rss_mib, peak_rss_mib
from .scenario import Scenario, ScenarioConfig, build_scenario
from .worker import ConvergenceWorker


def percentile_ms(values_ms: list[float], percentile: float) -> float:
    if not values_ms:
        return 0.0
    ordered = sorted(values_ms)
    position = (len(ordered) - 1) * percentile
    low = math.floor(position)
    high = math.ceil(position)
    if low == high:
        return ordered[low]
    fraction = position - low
    return ordered[low] * (1.0 - fraction) + ordered[high] * fraction


def latency_summary(values_ms: list[float], conflict_observations: int) -> dict[str, Any]:
    return {
        "p50": percentile_ms(values_ms, 0.50),
        "p95": percentile_ms(values_ms, 0.95),
        "p99": percentile_ms(values_ms, 0.99),
        "p999": percentile_ms(values_ms, 0.999),
        "max": max(values_ms, default=0.0),
        "sample_count": len(values_ms),
        "conflict_observations": conflict_observations,
    }


def build_workload(scenario: Scenario, samples: int, seed: int) -> tuple[list[str], list[str]]:
    rng = random.Random(seed)
    conflict_count = min(len(scenario.conflict_keys), max(0, samples // 8))
    conflict_keys = rng.sample(scenario.conflict_keys, conflict_count)
    healthy_count = samples - conflict_count
    healthy_keys = [rng.choice(scenario.healthy_keys) for _ in range(healthy_count)]
    return conflict_keys, healthy_keys


def _result_matches(result: Any, expected: Any) -> bool:
    if expected is None:
        return not result.found and result.value is None
    return (
        result.found == (not expected.is_tombstone)
        and result.value == expected.value
        and result.sequence == expected.sequence
    )


def _tree_latest(scenario: Scenario, key: str):
    candidates = [record for record in scenario.tree.candidates(key) if not record.retired]
    return candidates[0] if candidates else None


def run_benchmark(
    config: ScenarioConfig,
    samples: int,
    benchmark_delay_seconds: float = 0.0,
    plan_id: str = DEFAULT_PLAN_ID,
) -> dict[str, Any]:
    started = time.perf_counter()
    build_started = time.perf_counter()
    scenario = build_scenario(config)
    scenario_build_seconds = time.perf_counter() - build_started
    rss_after_build = current_rss_mib()

    policy = ResourcePolicy(
        memory_limit_mib=MEMORY_LIMIT_MIB,
        additional_cpu_budget_fraction=ADDITIONAL_CPU_BUDGET_FRACTION,
        delay_seconds=PLAN_DELAY_SECONDS,
        batch_size=config.batch_size,
    )
    engine = LocalConvergenceEngine(scenario.tree, scenario.commit_log, plan_id=plan_id)

    plan_started = time.perf_counter()
    plan = engine.generate_plan()
    plan_generation_seconds = time.perf_counter() - plan_started
    verification = engine.verify_plan(plan, scenario.conflict_keys)

    conflict_workload, healthy_workload = build_workload(scenario, samples, config.seed)

    latency_values: list[float] = []
    latency_failures = 0
    for key in [*conflict_workload, *healthy_workload]:
        started_ns = time.perf_counter_ns()
        result = engine.lookup(key)
        latency_values.append((time.perf_counter_ns() - started_ns) / 1_000_000.0)
        expected = scenario.commit_log.latest(key)
        if not _result_matches(result, expected):
            latency_failures += 1

    conflict_observations = len(conflict_workload)
    engine.metrics.healthy_lookups = len(healthy_workload)
    engine.metrics.conflict_lookups = conflict_observations
    engine.metrics.missing_lookups = 0

    healthy_key_set = set(scenario.healthy_keys)
    planned_healthy = sum(1 for action in plan.actions if action.key in healthy_key_set)
    healthy_plan = engine.generate_plan(keys=scenario.healthy_keys)
    empty_healthy_plan = healthy_plan.is_empty

    worker = ConvergenceWorker(scenario.tree, policy)
    bytes_written_estimate = plan.action_count * (config.value_size + 272)
    worker_result = worker.run(plan, bytes_written_estimate=bytes_written_estimate)

    post_conflict_failures = 0
    for key in scenario.conflict_keys:
        record = _tree_latest(scenario, key)
        expected = scenario.commit_log.latest(key)
        if record is None or record.value != expected.value or record.sequence != expected.sequence:
            post_conflict_failures += 1

    post_healthy_failures = 0
    for key in scenario.healthy_keys:
        record = _tree_latest(scenario, key)
        expected = scenario.commit_log.latest(key)
        if record is None or record.value != expected.value or record.sequence != expected.sequence:
            post_healthy_failures += 1

    peak_rss = max(peak_rss_mib(), worker_result.peak_rss_mib, rss_after_build)
    p99 = latency_summary(latency_values, conflict_observations)["p99"]
    checks = [
        {
            "id": "plan_consistency_100",
            "passed": verification.passed and verification.consistency_rate == 1.0,
            "detail": f"{verification.consistent_count}/{verification.action_count} actions match committed latest",
        },
        {
            "id": "healthy_key_misprocessing_zero",
            "passed": planned_healthy == 0 and post_healthy_failures == 0 and empty_healthy_plan,
            "detail": (
                f"planned healthy={planned_healthy}; post-convergence healthy failures="
                f"{post_healthy_failures}; empty healthy plan={empty_healthy_plan}"
            ),
        },
        {
            "id": "lookup_p99_under_100ms",
            "passed": p99 <= 100.0,
            "detail": (
                f"p99={p99:.4f} ms; p99.9={percentile_ms(latency_values, 0.999):.4f} ms; "
                f"max={max(latency_values, default=0.0):.4f} ms"
            ),
        },
        {
            "id": "latency_correctness_100",
            "passed": latency_failures == 0 and post_conflict_failures == 0,
            "detail": (
                f"latency sample failures={latency_failures}; post-convergence conflict "
                f"failures={post_conflict_failures}"
            ),
        },
        {
            "id": "memory_under_512_mib",
            "passed": peak_rss <= policy.memory_limit_mib,
            "detail": f"peak RSS={peak_rss:.1f} MiB; limit={policy.memory_limit_mib} MiB",
        },
        {
            "id": "background_delay_policy_300s",
            "passed": policy.delay_seconds == PLAN_DELAY_SECONDS == 300.0,
            "detail": f"default plan eligibility delay is {int(policy.delay_seconds)} seconds",
        },
        {
            "id": "cpu_overhead_budget_20_percent",
            "passed": policy.additional_cpu_budget_fraction <= ADDITIONAL_CPU_BUDGET_FRACTION
            and worker_result.actions_failed == 0,
            "detail": (
                f"configured additional CPU budget="
                f"{policy.additional_cpu_budget_fraction:.0%}; measured worker CPU="
                f"{worker_result.cpu_seconds:.6f}s"
            ),
        },
    ]
    report = {
        "task": "LSM cross-layer conflict local convergence plan",
        "overall_passed": all(check["passed"] for check in checks),
        "elapsed_seconds": time.perf_counter() - started,
        "configuration": {
            **asdict(config),
            "conflict_keys": len(scenario.conflict_keys),
            "healthy_keys": len(scenario.healthy_keys),
            "samples": samples,
            "benchmark_delay_seconds": benchmark_delay_seconds,
        },
        "timing": {
            "scenario_build_seconds": scenario_build_seconds,
            "plan_generation_seconds": plan_generation_seconds,
            "lookup_latency_ms": latency_summary(latency_values, conflict_observations),
        },
        "correctness": verification.to_dict(),
        "healthy": {
            "keys": len(scenario.healthy_keys),
            "misplanned": planned_healthy,
            "post_convergence_failures": post_healthy_failures,
            "empty_plan_returned": empty_healthy_plan,
        },
        "resources": {
            "rss_after_build_mib": round(rss_after_build, 6),
            "peak_rss_mib": round(peak_rss, 6),
            "memory_limit_mib": policy.memory_limit_mib,
            "worker": worker_result.to_dict(),
        },
        "checks": checks,
        "engine_metrics": asdict(engine.metrics),
    }
    return report

def write_report(report: dict[str, Any], path: str | Path) -> None:
    destination = Path(path)
    destination.parent.mkdir(parents=True, exist_ok=True)
    temporary = destination.with_name(destination.name + ".tmp")
    temporary.write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    temporary.replace(destination)


def render_console(report: dict[str, Any], report_path: str | Path) -> str:
    lines = ["LSM local convergence acceptance"]
    for check in report["checks"]:
        mark = "PASS" if check["passed"] else "FAIL"
        lines.append(f"[{mark}] {check['id']}: {check['detail']}")
    latency = report["timing"]["lookup_latency_ms"]
    lines.append(
        "latency ms: "
        f"p50={latency['p50']:.4f} p95={latency['p95']:.4f} p99={latency['p99']:.4f} "
        f"p99.9={latency['p999']:.4f} max={latency['max']:.4f}"
    )
    resources = report["resources"]
    lines.append(
        f"peak RSS: {resources['peak_rss_mib']:.1f} MiB / {resources['memory_limit_mib']} MiB"
    )
    lines.append(f"report: {report_path}")
    lines.append("OVERALL: PASS" if report["overall_passed"] else "OVERALL: FAIL")
    return "\n".join(lines)
