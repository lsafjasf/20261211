from __future__ import annotations

import math
from collections.abc import Iterable, Sequence


def percentile(values: Sequence[float] | Iterable[float], quantile: float) -> float:
    """Return a nearest-rank-free linear interpolation percentile.

    The implementation is deterministic and uses no third-party dependency.
    ``quantile`` is in ``[0, 1]``; an empty sequence yields ``0.0``.
    """
    ordered = sorted(float(value) for value in values)
    if not ordered:
        return 0.0
    if quantile <= 0.0:
        return ordered[0]
    if quantile >= 1.0:
        return ordered[-1]
    position = (len(ordered) - 1) * quantile
    lower = math.floor(position)
    upper = math.ceil(position)
    if lower == upper:
        return ordered[lower]
    fraction = position - lower
    return ordered[lower] * (1.0 - fraction) + ordered[upper] * fraction


def summarize_latencies(values: Sequence[float]) -> dict[str, float]:
    if not values:
        return {
            "count": 0.0,
            "p50_ms": 0.0,
            "p95_ms": 0.0,
            "p99_ms": 0.0,
            "max_ms": 0.0,
            "mean_ms": 0.0,
        }
    return {
        "count": float(len(values)),
        "p50_ms": percentile(values, 0.50),
        "p95_ms": percentile(values, 0.95),
        "p99_ms": percentile(values, 0.99),
        "max_ms": max(values),
        "mean_ms": sum(values) / len(values),
    }


def clamp(value: float, low: float, high: float) -> float:
    return max(low, min(high, value))
