"""Admission policy that sheds traffic by memory-pressure level."""

from __future__ import annotations

import random
from collections.abc import Callable

from .levels import Level, Priority


class TieredShedder:
    """Probabilistic admission controller.

 Each cell is an admission probability (1.0 = always admit). Critical
 traffic is never shed so its success rate depends only on the cache and
 worker budget, not on this policy. Lower priorities take progressively
 larger cuts, with low-priority throughput floored at 40% even at
 ``CRITICAL`` (the stated degradation budget).
 """

    ADMISSION: dict[Level, dict[Priority, float]] = {
        Level.NORMAL: {
            Priority.CRITICAL: 1.0,
            Priority.HIGH: 1.0,
            Priority.NORMAL: 1.0,
            Priority.LOW: 1.0,
        },
        Level.ELEVATED: {
            Priority.CRITICAL: 1.0,
            Priority.HIGH: 1.0,
            Priority.NORMAL: 0.95,
            Priority.LOW: 0.90,
        },
        Level.HIGH: {
            Priority.CRITICAL: 1.0,
            Priority.HIGH: 0.98,
            Priority.NORMAL: 0.80,
            Priority.LOW: 0.55,
        },
        Level.CRITICAL: {
            Priority.CRITICAL: 1.0,
            Priority.HIGH: 0.95,
            Priority.NORMAL: 0.60,
            Priority.LOW: 0.48,
        },
    }

    RECOVERY_TARGET_SECONDS = 2.0
    COOLDOWN_SECONDS = 10.0

    def __init__(
        self,
        rng: random.Random | None = None,
        clock: Callable[[], float] | None = None,
    ) -> None:
        self._rng = rng or random.Random()
        self._clock = clock
        self._time = 0.0
        self._cooldown_start: float | None = None
        self.previous_level = Level.NORMAL
        self.rejected: dict[Priority, int] = {priority: 0 for priority in Priority}
        self.accepted: dict[Priority, int] = {priority: 0 for priority in Priority}

    def _now(self) -> float:
        return self._clock() if self._clock is not None else self._time

    def advance(self, seconds: float) -> None:
        """Drive the internal clock when no real clock was injected."""

        self._time += seconds

    def on_level(self, level: Level) -> None:
        """Hook called by the host whenever the pressure level changes."""

        if self.previous_level > Level.NORMAL and level == Level.NORMAL:
            self._cooldown_start = self._now()
        self.previous_level = level

    def recovery_factor(self) -> float:
        """Ramp applied after relief; 1.0 outside the cooldown window."""

        if self._cooldown_start is None:
            return 1.0
        elapsed = self._now() - self._cooldown_start
        if elapsed >= self.COOLDOWN_SECONDS:
            self._cooldown_start = None
            return 1.0
        return min(1.0, elapsed / self.RECOVERY_TARGET_SECONDS)

    def admit(
        self, priority: Priority, level: Level, *, headroom_ok: bool = True
    ) -> bool:
        """Decide whether a request of ``priority`` may proceed."""

        probability = self.ADMISSION[level][priority]
        if priority != Priority.CRITICAL:
            probability *= self.recovery_factor()
        allowed = self._rng.random() < probability
        if allowed and not headroom_ok:
            allowed = False
        if allowed:
            self.accepted[priority] += 1
        else:
            self.rejected[priority] += 1
        return allowed

    def rejection_rate(self, priority: Priority) -> float:
        total = self.accepted[priority] + self.rejected[priority]
        return self.rejected[priority] / total if total else 0.0
