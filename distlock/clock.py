"""Clock abstraction so tests can control time without real sleeps."""

from __future__ import annotations

import threading
import time
from typing import Callable, Optional


class Clock:
    def now(self) -> float:
        raise NotImplementedError

    def sleep(self, seconds: float) -> None:
        raise NotImplementedError


class SystemClock(Clock):
    def now(self) -> float:
        return time.monotonic()

    def sleep(self, seconds: float) -> None:
        if seconds > 0:
            time.sleep(seconds)


class FakeClock(Clock):
    """Deterministic clock.

    ``advance`` wakes any ``sleep`` calls whose deadline has been reached,
    in deadline order, so multi-thread tests can exercise retention and
    timeout logic without wall-clock waiting.
    """

    def __init__(self, start: float = 0.0) -> None:
        self._now = start
        self._cond = threading.Condition()

    def now(self) -> float:
        with self._cond:
            return self._now

    def sleep(self, seconds: float) -> None:
        if seconds <= 0:
            return
        deadline = self.now() + seconds
        with self._cond:
            while self._now < deadline:
                # Wake on real wall time as well so threads that are not in
                # control of the virtual clock cannot block forever.
                self._cond.wait(timeout=min(0.01, max(seconds, 0.001)))

    def advance(self, seconds: float) -> None:
        with self._cond:
            self._now += seconds
            self._cond.notify_all()


def default_clock() -> Clock:
    return SystemClock()


def wait_for(
    predicate: Callable[[], bool],
    timeout: Optional[float],
    clock: Clock,
    interval: float,
) -> bool:
    """Poll ``predicate`` until true or until ``timeout`` seconds elapse.

    A ``None`` timeout waits forever. Returns the final predicate result.
    """
    deadline = None if timeout is None else clock.now() + timeout
    while True:
        if predicate():
            return True
        if deadline is not None and clock.now() >= deadline:
            return predicate()
        remaining = None
        if deadline is not None:
            remaining = max(0.0, deadline - clock.now())
        clock.sleep(interval if remaining is None else min(interval, remaining))
