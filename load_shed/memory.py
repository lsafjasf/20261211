"""RSS sampling and pressure-level state machine."""

from __future__ import annotations

import os
from collections.abc import Callable

from .levels import (
    DEFAULT_CONFIRM_TICKS,
    DEFAULT_ENTER_THRESHOLDS,
    DEFAULT_EXIT_MARGIN,
    Level,
)


def read_proc_rss() -> int:
    """Return current resident set size in bytes.

    Reads ``/proc/self/statm`` on Linux. Raises ``OSError`` on platforms
    without procfs so callers can inject their own sampler instead.
    """

    with open("/proc/self/statm", "r", encoding="ascii") as handle:
        fields = handle.read().split()
    page_size = os.sysconf("SC_PAGE_SIZE")
    return int(fields[1]) * page_size


class MemoryMonitor:
    """Maps RSS samples onto :class:`Level` with hysteresis.

 Enter thresholds are expressed as fractions of ``rss_limit_bytes``. A
 transition only commits after ``confirm_ticks`` consecutive samples on
 the same side of the relevant threshold, which keeps brief allocation
 spikes from flapping the admission policy. Exit thresholds sit
 ``exit_margin`` below each entry threshold.
 """

    def __init__(
        self,
        rss_limit_bytes: int,
        sampler: Callable[[], int] | None = None,
        enter_thresholds: tuple[float, ...] = DEFAULT_ENTER_THRESHOLDS,
        exit_margin: float = DEFAULT_EXIT_MARGIN,
        confirm_ticks: int = DEFAULT_CONFIRM_TICKS,
    ) -> None:
        if rss_limit_bytes <= 0:
            raise ValueError("rss_limit_bytes must be positive")
        if len(enter_thresholds) != 3 or list(enter_thresholds) != sorted(
            enter_thresholds
        ):
            raise ValueError("enter_thresholds must be three ascending fractions")
        if not 0 < exit_margin < min(enter_thresholds):
            raise ValueError("exit_margin must be a positive fraction")
        if confirm_ticks < 1:
            raise ValueError("confirm_ticks must be >= 1")

        self.rss_limit_bytes = rss_limit_bytes
        self._sampler = sampler or read_proc_rss
        self._enter = tuple(enter_thresholds)
        self._exit = tuple(fraction - exit_margin for fraction in enter_thresholds)
        self._confirm_ticks = confirm_ticks
        self.level = Level.NORMAL
        self.last_rss_bytes = 0
        self._candidate: Level | None = None
        self._candidate_hits = 0

    @property
    def exit_thresholds(self) -> tuple[float, ...]:
        """Fractions of the RSS limit at which each level is left."""

        return self._exit

    def level_for_rss(self, rss_bytes: int) -> Level:
        """Level that a raw RSS sample would enter without hysteresis."""

        ratio = rss_bytes / self.rss_limit_bytes
        candidate = Level.NORMAL
        for index, threshold in enumerate(self._enter):
            if ratio >= threshold:
                candidate = Level(index + 1)
        return candidate

    def sample(self) -> Level:
        """Take one RSS sample and advance the state machine."""

        rss_bytes = int(self._sampler())
        self.last_rss_bytes = rss_bytes
        ratio = rss_bytes / self.rss_limit_bytes

        target = Level.NORMAL
        if self.level > Level.NORMAL and ratio >= self._exit[self.level - 1]:
            target = self.level
        for index, threshold in enumerate(self._enter):
            if ratio >= threshold:
                target = Level(max(target, Level(index + 1)))

        if target == self.level:
            self._candidate = None
            self._candidate_hits = 0
            return self.level

        if target == self._candidate:
            self._candidate_hits += 1
        else:
            self._candidate = target
            self._candidate_hits = 1

        if self._candidate_hits >= self._confirm_ticks:
            self.level = target
            self._candidate = None
            self._candidate_hits = 0
        return self.level
