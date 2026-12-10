"""Bounded compaction budget with idempotent leases."""

from __future__ import annotations

import threading
import time

from .token import CancellationToken


class BudgetTimeout(TimeoutError):
    """The requested budget could not be acquired in time."""


class BudgetLease:
    """A reservation that must be returned exactly once."""

    __slots__ = ("_budget", "_bytes", "_slot", "_released", "_lock")

    def __init__(
        self, budget: "ResourceBudget", byte_count: int, slot: bool
    ) -> None:
        self._budget = budget
        self._bytes = byte_count
        self._slot = slot
        self._released = False
        self._lock = threading.Lock()

    @property
    def byte_count(self) -> int:
        return self._bytes

    @property
    def released(self) -> bool:
        return self._released

    def release(self) -> bool:
        with self._lock:
            if self._released:
                return False
            self._released = True
        self._budget._release(self._bytes, self._slot)
        return True

    def __enter__(self) -> "BudgetLease":
        return self

    def __exit__(self, *_: object) -> None:
        self.release()


class ResourceBudget:
    """A byte-and-slot budget shared by all compaction workers.

    Cancellation never reclaims a lease directly.  The worker returns it in
    ``finally``, which makes accounting deterministic and prevents a retired
    task from holding budget needed by its successor.
    """

    def __init__(self, capacity_bytes: int, max_tasks: int = 2) -> None:
        if capacity_bytes <= 0:
            raise ValueError("capacity_bytes must be positive")
        if max_tasks <= 0:
            raise ValueError("max_tasks must be positive")
        self._capacity_bytes = capacity_bytes
        self._max_tasks = max_tasks
        self._used_bytes = 0
        self._active_tasks = 0
        self._condition = threading.Condition()

    @property
    def capacity_bytes(self) -> int:
        return self._capacity_bytes

    @property
    def available_bytes(self) -> int:
        with self._condition:
            return self._capacity_bytes - self._used_bytes

    @property
    def active_tasks(self) -> int:
        with self._condition:
            return self._active_tasks

    def acquire(
        self,
        byte_count: int,
        timeout: float | None = None,
        token: CancellationToken | None = None,
    ) -> BudgetLease:
        if byte_count < 0:
            raise ValueError("byte_count cannot be negative")
        if byte_count > self._capacity_bytes:
            raise BudgetTimeout(
                f"request {byte_count} exceeds capacity {self._capacity_bytes}"
            )
        deadline = None if timeout is None else time.monotonic() + timeout
        with self._condition:
            while True:
                if token is not None and token.is_cancelled:
                    raise BudgetTimeout("cancelled while waiting for budget")
                capacity_ok = (
                    self._used_bytes + byte_count <= self._capacity_bytes
                    and self._active_tasks < self._max_tasks
                )
                if capacity_ok:
                    self._used_bytes += byte_count
                    self._active_tasks += 1
                    return BudgetLease(self, byte_count, slot=True)
                now = time.monotonic()
                if deadline is not None and now >= deadline:
                    raise BudgetTimeout("timed out waiting for compaction budget")
                wait_for = 0.05
                if deadline is not None:
                    wait_for = min(wait_for, max(0.0, deadline - now))
                self._condition.wait(wait_for)

    def _release(self, byte_count: int, slot: bool) -> None:
        with self._condition:
            self._used_bytes -= byte_count
            if slot:
                self._active_tasks -= 1
            if self._used_bytes < 0 or self._active_tasks < 0:
                raise RuntimeError("compaction budget accounting underflow")
            self._condition.notify_all()
