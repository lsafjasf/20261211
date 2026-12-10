"""Lightweight in-process metrics for the credential migration."""

from __future__ import annotations

import bisect
import threading


class Metrics:
    """Counters plus a latency reservoir used for percentile reporting."""

    def __init__(self) -> None:
        self._lock = threading.Lock()
        self._latencies_ms: list[float] = []
        self.auth_success = 0
        self.auth_failure = 0
        self.identity_mismatch = 0
        self.legacy_fallback_used = 0
        self.legacy_hash_upgraded = 0

    def record_success(self, latency_ms: float) -> None:
        with self._lock:
            self.auth_success += 1
            bisect.insort(self._latencies_ms, latency_ms)

    def record_failure(self, latency_ms: float) -> None:
        with self._lock:
            self.auth_failure += 1
            bisect.insort(self._latencies_ms, latency_ms)

    def record_identity_mismatch(self) -> None:
        with self._lock:
            self.identity_mismatch += 1

    def record_legacy_fallback(self) -> None:
        with self._lock:
            self.legacy_fallback_used += 1

    def record_upgrade(self) -> None:
        with self._lock:
            self.legacy_hash_upgraded += 1

    def percentile(self, percentile: float) -> float:
        """Return the requested percentile (0-100) of recorded latency."""
        with self._lock:
            if not self._latencies_ms:
                return 0.0
            if not 0 < percentile <= 100:
                raise ValueError("percentile must be within (0, 100]")
            index = min(
                len(self._latencies_ms) - 1,
                int(round((percentile / 100.0) * len(self._latencies_ms))) - 1,
            )
            return self._latencies_ms[max(index, 0)]

    def snapshot(self) -> dict[str, int | float]:
        with self._lock:
            return {
                "auth_success": self.auth_success,
                "auth_failure": self.auth_failure,
                "identity_mismatch": self.identity_mismatch,
                "legacy_fallback_used": self.legacy_fallback_used,
                "legacy_hash_upgraded": self.legacy_hash_upgraded,
                "p99_ms": self.percentile(99.0),
                "samples": len(self._latencies_ms),
            }
