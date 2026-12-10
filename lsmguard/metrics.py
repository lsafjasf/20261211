"""Latency and summary-health metrics."""

from __future__ import annotations

import math
import time
from collections import deque
from dataclasses import asdict, dataclass
from threading import Lock
from typing import Iterable


def percentile(values: Iterable[float], quantile: float) -> float:
    ordered = sorted(values)
    if not ordered:
        return 0.0
    quantile = min(1.0, max(0.0, quantile))
    index = max(0, min(len(ordered) - 1, math.ceil(quantile * len(ordered)) - 1))
    return ordered[index]


class LatencyRecorder:
    def __init__(self, max_samples: int = 100_000):
        self._samples: deque[float] = deque(maxlen=max_samples)
        self._lock = Lock()

    def observe_ns(self, elapsed_ns: int) -> None:
        with self._lock:
            self._samples.append(elapsed_ns / 1_000_000.0)

    def snapshot(self) -> dict[str, float]:
        with self._lock:
            values = list(self._samples)
        return {
            "count": len(values),
            "p50_ms": percentile(values, 0.50),
            "p95_ms": percentile(values, 0.95),
            "p99_ms": percentile(values, 0.99),
            "max_ms": max(values, default=0.0),
        }


@dataclass(frozen=True)
class EngineCounters:
    lookups: int = 0
    memtable_hits: int = 0
    existing_hits: int = 0
    missing: int = 0
    tombstones: int = 0
    summary_queries: int = 0
    fallback_queries: int = 0
    existing_summary_hits: int = 0
    existing_summary_positive: int = 0
    existing_fallback_hits: int = 0
    existing_healthy_fallback_hits: int = 0
    summary_corruptions: int = 0
    rebuilds: int = 0
    rebuild_failures: int = 0

    def to_dict(self) -> dict[str, int]:
        return asdict(self)


class CpuThrottle:
    """Keep the rebuild thread at or below a fraction of one CPU core.

    ``thread_time`` excludes unrelated query threads, so normal foreground
    traffic does not make the limiter sleep disproportionately.
    """

    def __init__(self, ratio: float = 0.18):
        if ratio <= 0:
            raise ValueError("CPU ratio must be positive")
        self.ratio = min(1.0, ratio)
        self._started_proc = time.thread_time()
        self._started_wall = time.monotonic()
        self._slept = 0.0

    def after_chunk(self) -> None:
        if self.ratio >= 1.0:
            return
        consumed = time.thread_time() - self._started_proc
        elapsed = time.monotonic() - self._started_wall
        target_elapsed = consumed / self.ratio
        if target_elapsed > elapsed:
            delay = target_elapsed - elapsed
            time.sleep(delay)
            self._slept += delay

    @property
    def cpu_fraction(self) -> float:
        consumed = time.thread_time() - self._started_proc
        elapsed = max(1e-9, time.monotonic() - self._started_wall)
        return consumed / elapsed
