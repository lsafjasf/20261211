"""Hard SLO gates for hot-unit CPU affinity migration."""

from __future__ import annotations

from dataclasses import dataclass

from .sim import RunMetrics

MIGRATION_SUCCESS_MIN = 1.0
P99_INCREASE_MAX = 0.15
EXTRA_CPU_MAX = 0.10
MAX_DEFER_S = 60.0
RSS_GROWTH_MAX_BYTES = 64 * 1024 * 1024


@dataclass(frozen=True)
class GateResult:
    name: str
    target: str
    observed: str
    passed: bool


def _p99_increase(baseline: RunMetrics, migration: RunMetrics) -> float:
    if baseline.p99_ms <= 0:
        return 0.0
    return max(0.0, migration.p99_ms / baseline.p99_ms - 1.0)


def _extra_cpu_ratio(migration: RunMetrics) -> float:
    if migration.request_cpu_ms <= 0:
        return 0.0
    return migration.migration_cpu_ms / migration.request_cpu_ms


def evaluate(baseline: RunMetrics, migration: RunMetrics) -> list[GateResult]:
    p99_delta = _p99_increase(baseline, migration)
    cpu_ratio = _extra_cpu_ratio(migration)
    rss_growth = migration.rss_growth_bytes
    results = [
        GateResult(
            "migration success rate",
            "100%",
            f"{migration.success_ratio * 100:.4f}% "
            f"({migration.migrations_succeeded}/{migration.migrations_requested})",
            migration.migrations_requested > 0
            and migration.success_ratio >= MIGRATION_SUCCESS_MIN,
        ),
        GateResult(
            "p99 increase",
            "<= 15%",
            f"{p99_delta * 100:.2f}% "
            f"({baseline.p99_ms:.2f} -> {migration.p99_ms:.2f} ms)",
            p99_delta <= P99_INCREASE_MAX,
        ),
        GateResult(
            "extra CPU",
            "<= 10%",
            f"{cpu_ratio * 100:.3f}% "
            f"({migration.migration_cpu_ms:.1f}/{migration.request_cpu_ms:.1f} ms)",
            cpu_ratio <= EXTRA_CPU_MAX,
        ),
        GateResult(
            "scheduling deferral",
            "<= 60 s",
            f"{migration.max_defer_s:.3f} s",
            migration.max_defer_s <= MAX_DEFER_S,
        ),
        GateResult(
            "RSS growth",
            "<= 64 MiB",
            f"{rss_growth / 1024 / 1024:.2f} MiB",
            rss_growth <= RSS_GROWTH_MAX_BYTES,
        ),
        GateResult(
            "session binding changes",
            "0",
            str(migration.identity_mismatches),
            migration.identity_mismatches == 0,
        ),
        GateResult(
            "request failures",
            "0",
            str(migration.request_failures),
            migration.request_failures == 0,
        ),
    ]
    return results


def all_passed(results: list[GateResult]) -> bool:
    return all(result.passed for result in results)


def metrics_dict(baseline: RunMetrics, migration: RunMetrics) -> dict:
    p99_delta = _p99_increase(baseline, migration)
    cpu_ratio = _extra_cpu_ratio(migration)
    return {
        "migrations_requested": migration.migrations_requested,
        "migrations_succeeded": migration.migrations_succeeded,
        "migration_success_ratio": migration.success_ratio,
        "p99_baseline_ms": baseline.p99_ms,
        "p99_migration_ms": migration.p99_ms,
        "p99_increase_ratio": p99_delta,
        "request_cpu_ms": migration.request_cpu_ms,
        "migration_cpu_ms": migration.migration_cpu_ms,
        "extra_cpu_ratio": cpu_ratio,
        "max_deferral_s": migration.max_defer_s,
        "rss_growth_bytes": migration.rss_growth_bytes,
        "identity_mismatches": migration.identity_mismatches,
        "request_failures": migration.request_failures,
        "requests": migration.requests,
        "baseline_requests": baseline.requests,
    }


def evaluate_metrics(data: dict) -> list[GateResult]:
    """Evaluate an externally supplied metric JSON payload."""

    requested = int(data.get("migrations_requested", 0))
    succeeded = int(data.get("migrations_succeeded", 0))
    success_ratio = (succeeded / requested) if requested else 1.0
    p99_delta = float(data.get("p99_increase_ratio", 0.0))
    cpu_ratio = float(data.get("extra_cpu_ratio", 0.0))
    defer = float(data.get("max_deferral_s", 0.0))
    rss_growth = int(data.get("rss_growth_bytes", 0))
    identity_mismatches = int(data.get("identity_mismatches", 0))
    failures = int(data.get("request_failures", 0))
    return [
        GateResult("migration success rate", "100%",
                   f"{success_ratio * 100:.4f}%",
                   requested > 0 and success_ratio >= MIGRATION_SUCCESS_MIN),
        GateResult("p99 increase", "<= 15%",
                   f"{p99_delta * 100:.2f}%",
                   p99_delta <= P99_INCREASE_MAX),
        GateResult("extra CPU", "<= 10%",
                   f"{cpu_ratio * 100:.3f}%",
                   cpu_ratio <= EXTRA_CPU_MAX),
        GateResult("scheduling deferral", "<= 60 s",
                   f"{defer:.3f} s", defer <= MAX_DEFER_S),
        GateResult("RSS growth", "<= 64 MiB",
                   f"{rss_growth / 1024 / 1024:.2f} MiB",
                   rss_growth <= RSS_GROWTH_MAX_BYTES),
        GateResult("session binding changes", "0",
                   str(identity_mismatches), identity_mismatches == 0),
        GateResult("request failures", "0",
                   str(failures), failures == 0),
    ]


__all__ = [
    "GateResult",
    "all_passed",
    "evaluate",
    "evaluate_metrics",
    "metrics_dict",
]
