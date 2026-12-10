"""Thread-safe operational counters for compaction and reads."""

from __future__ import annotations

import threading
from dataclasses import asdict, dataclass


@dataclass(frozen=True, slots=True)
class MetricsSnapshot:
    reads: int
    read_errors: int
    compactions_started: int
    compactions_committed: int
    compactions_cancelled: int
    compactions_failed: int
    input_bytes: int
    output_bytes: int
    max_cleanup_seconds: float
    max_resource_release_seconds: float

    def as_dict(self) -> dict[str, int | float]:
        return asdict(self)


class Metrics:
    def __init__(self) -> None:
        self._lock = threading.Lock()
        self._reads = 0
        self._read_errors = 0
        self._started = 0
        self._committed = 0
        self._cancelled = 0
        self._failed = 0
        self._input_bytes = 0
        self._output_bytes = 0
        self._max_cleanup_seconds = 0.0
        self._max_release_seconds = 0.0

    def read_started(self) -> None:
        with self._lock:
            self._reads += 1

    def read_failed(self) -> None:
        with self._lock:
            self._read_errors += 1

    def compaction_started(self) -> None:
        with self._lock:
            self._started += 1

    def compaction_finished(
        self,
        status: str,
        *,
        input_bytes: int = 0,
        output_bytes: int = 0,
        cleanup_seconds: float = 0.0,
        release_seconds: float = 0.0,
    ) -> None:
        with self._lock:
            if status == "committed":
                self._committed += 1
            elif status == "cancelled":
                self._cancelled += 1
            else:
                self._failed += 1
            self._input_bytes += input_bytes
            self._output_bytes += output_bytes
            self._max_cleanup_seconds = max(
                self._max_cleanup_seconds, cleanup_seconds
            )
            self._max_release_seconds = max(
                self._max_release_seconds, release_seconds
            )

    def snapshot(self) -> MetricsSnapshot:
        with self._lock:
            return MetricsSnapshot(
                reads=self._reads,
                read_errors=self._read_errors,
                compactions_started=self._started,
                compactions_committed=self._committed,
                compactions_cancelled=self._cancelled,
                compactions_failed=self._failed,
                input_bytes=self._input_bytes,
                output_bytes=self._output_bytes,
                max_cleanup_seconds=self._max_cleanup_seconds,
                max_resource_release_seconds=self._max_release_seconds,
            )
