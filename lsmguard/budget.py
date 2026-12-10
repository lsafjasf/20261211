"""Explicit accounting for bounded read-side memory."""

from __future__ import annotations

import os
import threading

from .errors import BudgetExceededError


class ReadBudget:
    """Track transient reads and persistent summary snapshots.

    The limit is enforced before every allocation, so a lookup cannot grow the
    read-side working set past the configured cap.
    """

    def __init__(self, limit_bytes: int):
        if limit_bytes <= 0:
            raise ValueError("read memory limit must be positive")
        self.limit_bytes = limit_bytes
        self._current = 0
        self.peak_bytes = 0
        self.total_read_bytes = 0
        self._lock = threading.Lock()

    def _reserve(self, amount: int) -> None:
        with self._lock:
            if self._current + amount > self.limit_bytes:
                raise BudgetExceededError(
                    f"read budget exceeded: {self._current + amount} > "
                    f"{self.limit_bytes}"
                )
            self._current += amount
            self.peak_bytes = max(self.peak_bytes, self._current)

    def _release(self, amount: int) -> None:
        with self._lock:
            self._current -= amount
            if self._current < 0:
                raise RuntimeError("read budget accounting underflow")

    def read(self, fd: int, offset: int, length: int) -> bytes:
        self._reserve(length)
        try:
            data = os.pread(fd, length, offset)
            self.total_read_bytes += len(data)
            return data
        finally:
            self._release(length)

    def hold(self, amount: int) -> None:
        self._reserve(amount)

    def release(self, amount: int) -> None:
        self._release(amount)

    @property
    def current_bytes(self) -> int:
        with self._lock:
            return self._current
