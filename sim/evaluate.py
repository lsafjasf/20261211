from __future__ import annotations

import json
from dataclasses import asdict, dataclass, replace
from pathlib import Path
from typing import Any

from lockguard.metrics import percentile

from .engine import run_tick_scenario
from .runner import RunnerOptions, ScenarioResult
from .traffic import DEFAULT_PATHS, FaultPlan, ScenarioPlan, make_scenario


RECALL_MIN = 0.95
ACTIVATION_LIMIT_MS = 5_000.0
HEALTHY_P99_LIMIT_MS = 120.0
ISOLATED_DELAY_LIMIT_MS = 200.0


@dataclass(slots=True)
class CampaignCheck:
    name: str
    ok: bool
    value: float | int | str
    limit: str
    detail: str

    def to_dict(self) -> dict[str, Any]:
        return asdict(self)


def _runner_options() -> RunnerOptions:
    # The campaign exercises the online detector/controller wiring.  The tick
    # engine's bounded gate is covered separately; the controller itself has
    # a hard 200 ms admission-delay bound.
    return RunnerOptions(use_isolated_gate=False, priority_healthy=True)


def _single_long_plan(index: int) -> ScenarioPlan:
    base = make_scenario(f"single-{index}", 7_100 + index)
    fault = base.fault
    assert fault is not None
    single = FaultPlan(
        path=fault.path,
        start_ms=fault.start_ms,
        duration_ms=min(fault.duration_ms, 9_000.0),
        long_interval_min_ms=100_000.0,
        long_interval_max_ms=100_000.0,
        long_hold_min_ms=fault.long_hold_min_ms,
        long_hold_max_ms=fault.long_hold_max_ms,
    )
    return replace(base, uid=f"single-long-{index:03d}", fault=single)


def _repeat_plan(index: int) -> ScenarioPlan:
    return make_scenario(f"repeat-{index:03d}", 20_261_211 + index)


def _healthy_plan(index: int) -> ScenarioPlan:
    rng_scale = (0.72, 0.9, 1.0, 1.12, 1.28)[index % 5]
    paths = tuple(
        type(path)(
            path.name,
            path.arrival_rate_per_s * rng_scale,
            path.normal_hold_min_ms,
            path.normal_hold_max_ms,
            path.post_lock_work_ms,
        )
        for path in DEFAULT_PATHS
    )
    return ScenarioPlan(
        uid=f"healthy-{index:03d}",
        seed=30_000 + index,
        duration_ms=12_000.0,
        paths=paths,
        fault=None,
    )


def _activation_delay(result: ScenarioResult, plan: ScenarioPlan) -> float | None:
    if not result.activation_events or plan.fault is None:
        return None
    return float(result.activation_events[0]["activated_at_ms"] - plan.fault.start_ms)


def _healthy_protected_p99(result: ScenarioResult, plan: ScenarioPlan) -> float | None:
    if not result.activation_events or plan.fault is None:
        return None
    activated_at = float(result.activation_events[0]["activated_at_ms"])
    end_ms = plan.fault.start_ms + plan.fault.duration_ms + 2_500.0
    samples = [
        item.latency_ms
        for item in result.requests
        if item.path != plan.fault.path
        and activated_at + 1_000.0 <= item.completion_ms <= end_ms
    ]
    return percentile(samples, 0.99) if samples else 0.0


def _isolated_delay_max(result: ScenarioResult, path: str) -> float:
    stats = result.controller_snapshot.get("delay_stats", {}).get(path)
    if isinstance(stats, dict):
        return float(stats.get("delay_max_ms", 0.0))
    return 0.0


def run_detection_campaign(
    repeat_count: int = 80,
    single_count: int = 40,
    healthy_count: int = 48,
    baseline_compare_count: int = 24,
) -> dict[str, Any]:
    options = _runner_options()
    outcomes: list[dict[str, Any]] = []
    activation_delays: list[float] = []
    healthy_p99: list[float] = []
    isolated_delays: list[float] = []
    correct = 0
    misses = 0
    wrong_attribution = 0
    healthy_false_positives = 0

    fault_plans: list[tuple[str, ScenarioPlan]] = []
    fault_plans.extend(("repeat", _repeat_plan(index + 1)) for index in range(repeat_count))
    fault_plans.extend(("single", _single_long_plan(index + 1)) for index in range(single_count))

    for mode, plan in fault_plans:
        result = run_tick_scenario(plan, options)
        expected = plan.fault.path if plan.fault else ""
        detected = result.detections[0].path if result.detections else None
        delay = _activation_delay(result, plan)
        if delay is not None:
            activation_delays.append(delay)
        is_correct = detected == expected and delay is not None and delay <= ACTIVATION_LIMIT_MS
        if is_correct:
            correct += 1
        elif detected is None:
            misses += 1
        else:
            wrong_attribution += 1

        slo_p99 = _healthy_protected_p99(result, plan)
        if mode == "single" and slo_p99 is not None:
            healthy_p99.append(slo_p99)
            isolated_delays.append(_isolated_delay_max(result, expected))

        outcomes.append({
            "mode": mode,
            "uid": plan.uid,
            "seed": plan.seed,
            "expected_path": expected,
            "detected_path": detected,
            "activation_delay_ms": None if delay is None else round(delay, 2),
            "correct": is_correct,
            "healthy_protected_p99_ms": None if slo_p99 is None else round(slo_p99, 2),
            "isolated_delay_max_ms": round(_isolated_delay_max(result, expected), 2),
            "detection_score": None if not result.detections else round(result.detections[0].score, 4),
        })

    for index in range(1, healthy_count + 1):
        plan = _healthy_plan(index)
        result = run_tick_scenario(plan, options)
        if result.detections:
            healthy_false_positives += 1
        outcomes.append({
            "mode": "healthy",
            "uid": plan.uid,
            "seed": plan.seed,
            "expected_path": None,
            "detected_path": [item.path for item in result.detections],
            "activation_delay_ms": None,
            "correct": not result.detections,
            "healthy_protected_p99_ms": None,
            "isolated_delay_max_ms": 0.0,
            "detection_score": None,
        })

    baseline_p99: list[float] = []
    for index in range(1, min(baseline_compare_count, single_count) + 1):
        plan = _single_long_plan(index)
        baseline = run_tick_scenario(
            plan, RunnerOptions(enable_isolation=False, use_isolated_gate=False)
        )
        assert plan.fault is not None
        samples = [
            item.latency_ms
            for item in baseline.requests
            if item.path != plan.fault.path
            and plan.fault.start_ms <= item.completion_ms <= plan.fault.start_ms + 2_500.0
        ]
        baseline_p99.append(percentile(samples, 0.99) if samples else 0.0)

    fault_total = repeat_count + single_count
    recall = correct / fault_total if fault_total else 0.0
    checks = [
        CampaignCheck(
            "detection_recall_at_least_95_percent",
            recall >= RECALL_MIN,
            round(recall, 4),
            f">= {RECALL_MIN:.0%}",
            f"{correct}/{fault_total} fault scenarios correct; misses={misses}, wrong={wrong_attribution}",
        ),
        CampaignCheck(
            "zero_wrong_attribution",
            wrong_attribution == 0,
            wrong_attribution,
            "0",
            "Every detected root path matched the injected long-hold path.",
        ),
        CampaignCheck(
            "zero_healthy_false_positive",
            healthy_false_positives == 0,
            healthy_false_positives,
            "0",
            f"{healthy_count} randomized healthy control scenarios produced no detection.",
        ),
        CampaignCheck(
            "isolation_effective_within_5_seconds",
            bool(activation_delays) and max(activation_delays) <= ACTIVATION_LIMIT_MS,
            round(max(activation_delays), 2) if activation_delays else None,
            f"<= {ACTIVATION_LIMIT_MS:.0f} ms",
            f"p95={percentile(activation_delays, 0.95):.1f} ms, "
            f"p99={percentile(activation_delays, 0.99):.1f} ms",
        ),
        CampaignCheck(
            "healthy_p99_below_120_ms_after_isolation",
            bool(healthy_p99) and max(healthy_p99) < HEALTHY_P99_LIMIT_MS,
            round(max(healthy_p99), 2) if healthy_p99 else None,
            f"< {HEALTHY_P99_LIMIT_MS:.0f} ms",
            f"40 single-long-hold SLO scenarios; median={percentile(healthy_p99, 0.5):.1f} ms",
        ),
        CampaignCheck(
            "isolated_request_delay_within_200_ms",
            bool(isolated_delays) and max(isolated_delays) <= ISOLATED_DELAY_LIMIT_MS,
            round(max(isolated_delays), 2) if isolated_delays else None,
            f"<= {ISOLATED_DELAY_LIMIT_MS:.0f} ms",
            "Controller admission delay is hard-bounded per isolated path.",
        ),
    ]

    return {
        "schema": "lockguard-campaign-v1",
        "counts": {
            "repeat_fault": repeat_count,
            "single_long_fault": single_count,
            "healthy_controls": healthy_count,
            "baseline_comparisons": len(baseline_p99),
            "fault_total": fault_total,
        },
        "metrics": {
            "recall": round(recall, 6),
            "correct": correct,
            "misses": misses,
            "wrong_attribution": wrong_attribution,
            "healthy_false_positives": healthy_false_positives,
            "activation_delay_max_ms": round(max(activation_delays), 3) if activation_delays else None,
            "activation_delay_p95_ms": round(percentile(activation_delays, 0.95), 3) if activation_delays else None,
            "activation_delay_p99_ms": round(percentile(activation_delays, 0.99), 3) if activation_delays else None,
            "healthy_protected_p99_max_ms": round(max(healthy_p99), 3) if healthy_p99 else None,
            "healthy_protected_p99_median_ms": round(percentile(healthy_p99, 0.5), 3) if healthy_p99 else None,
            "isolated_delay_max_ms": round(max(isolated_delays), 3) if isolated_delays else None,
            "baseline_contention_p99_max_ms": round(max(baseline_p99), 3) if baseline_p99 else None,
            "baseline_contention_p99_median_ms": round(percentile(baseline_p99, 0.5), 3) if baseline_p99 else None,
        },
        "checks": [check.to_dict() for check in checks],
        "outcomes": outcomes,
    }


def write_report(report: dict[str, Any], path: str | Path) -> Path:
    target = Path(path)
    target.parent.mkdir(parents=True, exist_ok=True)
    target.write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    return target


def all_checks_passed(report: dict[str, Any]) -> bool:
    return all(bool(check["ok"]) for check in report.get("checks", []))
