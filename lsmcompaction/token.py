"""Cooperative cancellation primitives."""

from __future__ import annotations

import threading
import time


class CompactionCancelled(RuntimeError):
    """Raised at a safe point after compaction cancellation."""


class CancellationToken:
    """A small, lock-free-on-read cancellation signal."""

    __slots__ = ("_cancelled", "_lock", "_reason", "_requested_at")

    def __init__(self) -> None:
        self._cancelled = False
        self._lock = threading.Lock()
        self._reason = ""
        self._requested_at: float | None = None

    @property
    def is_cancelled(self) -> bool:
        return self._cancelled

    @property
    def reason(self) -> str:
        return self._reason

    @property
    def requested_at(self) -> float | None:
        return self._requested_at

    def cancel(self, reason: str = "requested") -> bool:
        """Cancel once and return whether this call won the race."""

        with self._lock:
            if self._cancelled:
                return False
            self._cancelled = True
            self._reason = reason
            self._requested_at = time.monotonic()
            return True

    def throw_if_cancelled(self) -> None:
        if self._cancelled:
            raise CompactionCancelled(self._reason or "requested")
