from __future__ import annotations

import os
import threading
import time
from contextlib import contextmanager
from collections.abc import Iterator


@contextmanager
def cpu_affinity_limit(max_cpus: int) -> Iterator[int]:
    """Temporarily bind the process to at most ``max_cpus`` allowed CPUs."""
    if max_cpus < 1:
        raise ValueError("max_cpus must be positive")
    if not hasattr(os, "sched_getaffinity"):
        yield 0
        return

    original = os.sched_getaffinity(0)
    selected = set(sorted(original)[:max_cpus])
    os.sched_setaffinity(0, selected)
    try:
        yield len(selected)
    finally:
        os.sched_setaffinity(0, original)


class CpuPeakMonitor:
    """Sample process CPU usage and retain the highest observed core count."""

    def __init__(self, interval_seconds: float = 0.01) -> None:
        self.interval_seconds = interval_seconds
        self.peak_cores = 0.0
        self._stop = threading.Event()
        self._thread: threading.Thread | None = None
        self._last_cpu = 0.0
        self._last_wall = 0.0

    def start(self) -> None:
        self._last_cpu = time.process_time()
        self._last_wall = time.monotonic()
        self._thread = threading.Thread(
            target=self._sample_loop,
            name="cpu-peak-monitor",
            daemon=True,
        )
        self._thread.start()

    def stop(self) -> float:
        self._stop.set()
        if self._thread is not None:
            self._thread.join()
        self._sample()
        return self.peak_cores

    def _sample_loop(self) -> None:
        while not self._stop.wait(self.interval_seconds):
            self._sample()

    def _sample(self) -> None:
        cpu = time.process_time()
        wall = time.monotonic()
        elapsed = wall - self._last_wall
        if elapsed <= 0.0:
            return
        cores = max(0.0, (cpu - self._last_cpu) / elapsed)
        self.peak_cores = max(self.peak_cores, cores)
        self._last_cpu = cpu
        self._last_wall = wall
