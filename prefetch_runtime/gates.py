from __future__ import annotations

from dataclasses import dataclass
from typing import Any


P99_LIMIT_MS = 120.0
RSS_LIMIT_BYTES = 384 * 1024 * 1024
THROUGHPUT_RATIO_MIN = 0.90
DUPLICATE_RATE_LIMIT = 0.0001
UNACKED_REDUCTION_MIN = 0.70


@dataclass(frozen=True)
class GateCheck:
    name: str
    ok: bool
    actual: Any
    limit: str
    detail: str


def _check(name: str, ok: bool, actual: Any, limit: str, detail: str) -> GateCheck:
    return GateCheck(name=name, ok=bool(ok), actual=actual, limit=limit, detail=detail)


def evaluate_benchmark_report(report: dict[str, Any]) -> list[GateCheck]:
    scenarios = report.get("scenarios", {})
    adaptive_load = scenarios.get("adaptive_load", {})
    static_load = scenarios.get("static_load", {})
    stress = scenarios.get("budget_stress", {})
    high = adaptive_load.get("high", {})
    overall = adaptive_load.get("overall", {})
    stress_control = stress.get("control", {})
    summary = report.get("summary", {})

    checks: list[GateCheck] = []
    p99 = high.get("delivery_p99_ms")
    checks.append(_check(
        "delivery_p99_ms",
        p99 is not None and p99 <= P99_LIMIT_MS,
        p99,
        f"<= {P99_LIMIT_MS:.0f} ms",
        f"high-latency window p99={p99:.1f} ms" if isinstance(p99, (int, float)) else "missing p99",
    ))

    duplicate_candidates = [
        adaptive_load.get("overall", {}).get("duplicate_rate"),
        stress.get("overall", {}).get("duplicate_rate"),
    ]
    duplicate_rate = max(
        (value for value in duplicate_candidates if isinstance(value, (int, float))),
        default=None,
    )
    checks.append(_check(
        "duplicate_delivery_rate",
        duplicate_rate is not None and duplicate_rate < DUPLICATE_RATE_LIMIT,
        duplicate_rate,
        f"< {DUPLICATE_RATE_LIMIT:.4%}",
        f"max adaptive-scenario duplicate rate={duplicate_rate:.6%}" if isinstance(duplicate_rate, (int, float)) else "missing rate",
    ))

    rss_values = [
        scenario.get("overall", {}).get("rss_peak_bytes")
        for scenario in scenarios.values()
        if isinstance(scenario, dict)
    ]
    rss_peak = max((value for value in rss_values if isinstance(value, int)), default=None)
    checks.append(_check(
        "rss_peak_bytes",
        rss_peak is not None and rss_peak <= RSS_LIMIT_BYTES,
        rss_peak,
        f"<= {RSS_LIMIT_BYTES // 1024 // 1024} MiB",
        f"all benchmark scenarios RSS peak={rss_peak // 1024 // 1024 if rss_peak else 'missing'} MiB",
    ))

    throughput_ratio = summary.get("throughput_ratio_adaptive_vs_static")
    checks.append(_check(
        "throughput_ratio",
        throughput_ratio is not None and throughput_ratio >= THROUGHPUT_RATIO_MIN,
        throughput_ratio,
        f">= {THROUGHPUT_RATIO_MIN:.0%} of static baseline",
        f"adaptive/static high-window throughput ratio={throughput_ratio:.4f}" if isinstance(throughput_ratio, (int, float)) else "missing ratio",
    ))

    target_reduction = stress_control.get("target_reduction_vs_base")
    checks.append(_check(
        "prefetch_budget_reduction",
        target_reduction is not None and target_reduction >= UNACKED_REDUCTION_MIN,
        target_reduction,
        f">= {UNACKED_REDUCTION_MIN:.0%}",
        f"high-latency target budget reduction={target_reduction:.2%}" if isinstance(target_reduction, (int, float)) else "missing reduction",
    ))

    settled_reduction = stress_control.get("high_settled_reduction_vs_normal")
    checks.append(_check(
        "settled_unacked_reduction",
        settled_reduction is not None and settled_reduction >= UNACKED_REDUCTION_MIN - 1e-9,
        settled_reduction,
        f">= {UNACKED_REDUCTION_MIN:.0%} in settled window",
        f"settled unacked reduction vs normal={settled_reduction:.2%}" if isinstance(settled_reduction, (int, float)) else "missing settled reduction",
    ))

    settled_max = stress_control.get("high_settled_unacked_max")
    base_budget = stress_control.get("base_budget")
    settled_cap = base_budget * 0.30 + 1 if isinstance(base_budget, int) else None
    checks.append(_check(
        "settled_unacked_cap",
        settled_max is not None and settled_cap is not None and settled_max <= settled_cap,
        settled_max,
        f"<= {settled_cap} settled unacked",
        f"settled high-window unacked max={settled_max}",
    ))

    static_p99 = static_load.get("high", {}).get("delivery_p99_ms")
    checks.append(_check(
        "static_baseline_observed",
        isinstance(static_p99, (int, float)) and static_p99 > 0,
        static_p99,
        "static baseline must produce a measurable p99",
        f"static high-window p99={static_p99:.1f} ms" if isinstance(static_p99, (int, float)) else "missing",
    ))
    return checks


def evaluate_metrics(metrics: dict[str, float]) -> list[GateCheck]:
    """Evaluate a flat metrics JSON/Prometheus-derived mapping."""
    checks: list[GateCheck] = []
    p99 = metrics.get("delivery_p99_ms")
    if p99 is not None:
        checks.append(_check("delivery_p99_ms", p99 <= P99_LIMIT_MS, p99, f"<= {P99_LIMIT_MS:.0f} ms", "delivery p99"))
    rss = metrics.get("rss_bytes")
    if rss is not None:
        checks.append(_check("rss_bytes", rss <= RSS_LIMIT_BYTES, rss, "<= 384 MiB", "resident memory"))
    duplicate = metrics.get("duplicate_delivery_rate")
    if duplicate is not None:
        checks.append(_check("duplicate_delivery_rate", duplicate < DUPLICATE_RATE_LIMIT, duplicate, "< 0.01%", "duplicate delivery rate"))
    ratio = metrics.get("throughput_ratio_vs_baseline")
    if ratio is not None:
        checks.append(_check("throughput_ratio", ratio >= THROUGHPUT_RATIO_MIN, ratio, ">= 0.90", "throughput retention"))
    reduction = metrics.get("high_unacked_reduction")
    if reduction is not None:
        checks.append(_check("unacked_reduction", reduction >= UNACKED_REDUCTION_MIN, reduction, ">= 0.70", "high-latency unacked reduction"))
    return checks
