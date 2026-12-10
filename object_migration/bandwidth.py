"""Background-copy bandwidth limiting with a foreground reserve."""

from __future__ import annotations

import time
from collections.abc import Callable


class BandwidthGovernor:
    """Token bucket that leaves a fixed share of bandwidth for foreground work.

    With ``foreground_reserve_ratio=0.20`` the background copier may use at
    most 80% of the configured endpoint bandwidth. The bucket starts full and
    permits at most one second of burst.
    """

    def __init__(
        self,
        total_bytes_per_second: float,
        *,
        foreground_reserve_ratio: float = 0.20,
        clock: Callable[[], float] = time.monotonic,
        sleep: Callable[[float], None] = time.sleep,
    ) -> None:
        if total_bytes_per_second <= 0:
            raise ValueError("total_bytes_per_second must be positive")
        if not 0 <= foreground_reserve_ratio < 1:
            raise ValueError("foreground_reserve_ratio must be in [0, 1)")
        self.total_bytes_per_second = total_bytes_per_second
        self.foreground_reserve_ratio = foreground_reserve_ratio
        self.background_bytes_per_second = (
            total_bytes_per_second * (1.0 - foreground_reserve_ratio)
        )
        self._tokens = self.background_bytes_per_second
        self._updated_at = clock()
        self._clock = clock
        self._sleep = sleep
        self.bytes_consumed = 0
        self.seconds_throttled = 0.0

    def _refill(self) -> None:
        now = self._clock()
        elapsed = max(0.0, now - self._updated_at)
        self._tokens = min(
            self.background_bytes_per_second,
            self._tokens + elapsed * self.background_bytes_per_second,
        )
        self._updated_at = now

    def consume(self, size: int) -> None:
        if size < 0:
            raise ValueError("size must be non-negative")
        remaining = float(size)
        while remaining > 0:
            self._refill()
            chunk = min(remaining, self._tokens)
            self._tokens -= chunk
            remaining -= chunk
            self.bytes_consumed += int(chunk)
            if remaining > 0:
                wait_s = remaining / self.background_bytes_per_second
                self.seconds_throttled += wait_s
                self._sleep(wait_s)
                self._updated_at = self._clock()
                self._tokens = min(
                    self.background_bytes_per_second, remaining
                )
