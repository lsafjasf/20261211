"""SLO evaluation against the stated load-shedding requirements."""

from __future__ import annotations

from dataclasses import dataclass

from .levels import Priority
from .simulator import PhaseMetrics

CRITICAL_SUCCESS_FLOOR = 0.999
RSS_LIMIT_BYTES = 512 * 1024 * 1024
HIT_RATE_RELATIVE_DROP_FLOOR = 0.25
LOW_PRIORITY_THROUGHPUT_FLOOR = 0.40
RECOVERY_80PCT_SECONDS = 10.0


@dataclass(frozen=True)
class SLOResult:
    name: str
    target: str
    observed: str
    passed: bool


def evaluate(phases: list[PhaseMetrics]) -> list[SLOResult]:
    """Return one pass/fail result per requirement, in spec order."""

    baseline = next(phase for phase in phases if phase.name == "baseline")
    pressure = next(phase for phase in phases if phase.name == "pressure")
    recovery = next(phase for phase in phases if phase.name == "recovery_10s")

    critical_success = pressure.success_rate(Priority.CRITICAL)
    peak_rss = max(phase.max_rss_bytes for phase in phases)
    baseline_hit = baseline.hit_rate()
    pressure_hit = pressure.hit_rate()
    relative_hit_drop = (
        (baseline_hit - pressure_hit) / baseline_hit if baseline_hit else 0.0
    )
    low_ratio = (
        pressure.throughput(Priority.LOW) / baseline.throughput(Priority.LOW)
        if baseline.throughput(Priority.LOW)
        else 0.0
    )
    recovery_ratio = (
        recovery.throughput(Priority.LOW) / baseline.throughput(Priority.LOW)
        if baseline.throughput(Priority.LOW)
        else 0.0
    )

    return [
        SLOResult(
            "critical-request success rate",
            ">= 99.9%",
            f"{critical_success * 100:.3f}%",
            critical_success >= CRITICAL_SUCCESS_FLOOR,
        ),
        SLOResult(
            "peak RSS",
            "<= 512 MiB",
            f"{peak_rss / 1024 / 1024:.1f} MiB",
            peak_rss <= RSS_LIMIT_BYTES,
        ),
        SLOResult(
            "cache hit-rate relative drop",
            "<= 25%",
            f"{relative_hit_drop * 100:.1f}% "
            f"({baseline_hit * 100:.1f}% -> {pressure_hit * 100:.1f}%)",
            relative_hit_drop <= HIT_RATE_RELATIVE_DROP_FLOOR,
        ),
        SLOResult(
            "low-priority throughput under pressure",
            ">= 40% of baseline",
            f"{low_ratio * 100:.1f}% of baseline",
            low_ratio >= LOW_PRIORITY_THROUGHPUT_FLOOR,
        ),
        SLOResult(
            "low-priority throughput within 10s of relief",
            ">= 80% of baseline",
            f"{recovery_ratio * 100:.1f}% of baseline during first 10s after relief",
            recovery_ratio >= 0.80,
        ),
    ]


def all_passed(results: list[SLOResult]) -> bool:
    return all(result.passed for result in results)
