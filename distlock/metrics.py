"""Lightweight in-process metrics for lock acquisition latency and counters."""

from __future__ import annotations

import threading
from dataclasses import dataclass, field
from typing import Dict, List


class Histogram:
    def __init__(self) -> None:
        self._cond = threading.Lock()
        self._samples: List[float] = []

    def record(self, value: float) -> None:
        with self._cond:
            self._samples.append(value)

    def percentile(self, p: float) -> float:
        """Return the p-percentile (p in [0, 100]); 0.0 when empty."""
        if not 0 <= p <= 100:
            raise ValueError("p must be between 0 and 100")
        with self._cond:
            if not self._samples:
                return 0.0
            ordered = sorted(self._samples)
            if p == 100:
                return ordered[-1]
            rank = (p / 100.0) * (len(ordered) - 1)
            low = int(rank)
            high = min(low + 1, len(ordered) - 1)
            fraction = rank - low
            return ordered[low] * (1 - fraction) + ordered[high] * fraction

    @property
    def count(self) -> int:
        with self._cond:
            return len(self._samples)

    @property
    def max(self) -> float:
        with self._cond:
            return max(self._samples, default=0.0)

    def snapshot(self) -> List[float]:
        with self._cond:
            return list(self._samples)


@dataclass
class Metrics:
    acquire_wait: Histogram = field(default_factory=Histogram)
    grants_by_backend: Dict[str, int] = field(default_factory=dict)
    frozen_rejections: int = 0
    contention_retries: int = 0
    timeouts: int = 0
    _lock: threading.Lock = field(default_factory=threading.Lock, repr=False)

    def record_grant(self, backend_name: str) -> None:
        with self._lock:
            self.grants_by_backend[backend_name] = (
                self.grants_by_backend.get(backend_name, 0) + 1
            )

    def record_frozen_rejection(self) -> None:
        with self._lock:
            self.frozen_rejections += 1

    def record_retry(self) -> None:
        with self._lock:
            self.contention_retries += 1

    def record_timeout(self) -> None:
        with self._lock:
            self.timeouts += 1

    def counters_snapshot(self) -> Dict[str, int]:
        with self._lock:
            return {
                "frozen_rejections": self.frozen_rejections,
                "contention_retries": self.contention_retries,
                "timeouts": self.timeouts,
                **{f"grants_{name}": n for name, n in self.grants_by_backend.items()},
            }
