"""Deterministic simulation harness for validating the SLO set."""

from __future__ import annotations

import math
import random
from dataclasses import dataclass, field

from .cache import BoundedLRUCache
from .levels import Level, Priority
from .memory import MemoryMonitor
from .shedder import TieredShedder

RSS_LIMIT_BYTES = 512 * 1024 * 1024
TICK_SECONDS = 0.1


class PressureDriver:
    """Piecewise-linear external memory pressure, independent of traffic."""

    def __init__(self, schedule: tuple[tuple[float, int], ...]) -> None:
        self.schedule = schedule

    def external_bytes(self, seconds: float) -> int:
        points = self.schedule
        if seconds <= points[0][0]:
            return points[0][1]
        if seconds >= points[-1][0]:
            return points[-1][1]
        for (t0, v0), (t1, v1) in zip(points, points[1:]):
            if t0 <= seconds <= t1:
                fraction = (seconds - t0) / (t1 - t0)
                return int(v0 + (v1 - v0) * fraction)
        return points[-1][1]


@dataclass
class Workload:
    """Zipf-hot, priority-mixed request stream."""

    rps: int = 400
    mix: tuple[tuple[Priority, float, int], ...] = (
        (Priority.CRITICAL, 0.10, 16),
        (Priority.HIGH, 0.20, 64),
        (Priority.NORMAL, 0.30, 256),
        (Priority.LOW, 0.40, 1024),
    )
    zipf_alpha: float = 1.15
    mean_request_bytes: int = 512 * 1024

    def __post_init__(self) -> None:
        self._cumulative = []
        running = 0.0
        for priority, weight, keyspace in self.mix:
            running += weight
            self._cumulative.append((running, priority, keyspace))
        self._harmonic = {
            keyspace: sum(1.0 / (rank**self.zipf_alpha) for rank in range(1, keyspace + 1))
            for _, _, keyspace in self.mix
        }

    def draw(self, rng: random.Random) -> tuple[Priority, int]:
        roll = rng.random()
        for cutoff, priority, keyspace in self._cumulative:
            if roll <= cutoff:
                break
        uniform = rng.random() * self._harmonic[keyspace]
        total = 0.0
        for rank in range(1, keyspace + 1):
            total += 1.0 / (rank**self.zipf_alpha)
            if total >= uniform:
                return priority, rank - 1
        return priority, keyspace - 1

    def requests_per_tick(self, rng: random.Random) -> int:
        mean = self.rps * TICK_SECONDS
        return max(0, int(round(rng.gauss(mean, math.sqrt(mean)))))


@dataclass
class PhaseMetrics:
    """Counters for one simulation phase (baseline / pressure / recovery)."""

    name: str
    start: float
    end: float
    admitted: dict[Priority, int] = field(default_factory=dict)
    rejected: dict[Priority, int] = field(default_factory=dict)
    succeeded: dict[Priority, int] = field(default_factory=dict)
    failed: dict[Priority, int] = field(default_factory=dict)
    cache_hits: int = 0
    cache_misses: int = 0
    max_rss_bytes: int = 0

    def __post_init__(self) -> None:
        for priority in Priority:
            self.admitted[priority] = 0
            self.rejected[priority] = 0
            self.succeeded[priority] = 0
            self.failed[priority] = 0

    @property
    def duration(self) -> float:
        return self.end - self.start

    def success_rate(self, priority: Priority) -> float:
        total = self.succeeded[priority] + self.failed[priority]
        return self.succeeded[priority] / total if total else 1.0

    def throughput(self, priority: Priority) -> float:
        return self.succeeded[priority] / self.duration if self.duration else 0.0

    def hit_rate(self) -> float:
        total = self.cache_hits + self.cache_misses
        return self.cache_hits / total if total else 0.0


@dataclass
class _Inflight:
    priority: Priority
    ready_tick: int
    memory_bytes: int


class SimulationEngine:
    """Tick-driven host wiring monitor, cache, shedder and workload."""

    PHASE_BASELINE = "baseline"
    PHASE_PRESSURE = "pressure"
    PHASE_RECOVERY = "recovery"
    PHASE_RECOVERY_10S = "recovery_10s"

    def __init__(
        self,
        *,
        pressure_driver: PressureDriver,
        workload: Workload | None = None,
        cache_bytes: int = 64 * 1024 * 1024,
        rss_limit_bytes: int = RSS_LIMIT_BYTES,
        pressure_at: float = 20.0,
        relief_at: float = 50.0,
        end_at: float = 70.0,
        seed: int = 20261211,
    ) -> None:
        self.driver = pressure_driver
        self.workload = workload or Workload()
        self.cache = BoundedLRUCache(cache_bytes)
        self.rss_limit_bytes = rss_limit_bytes
        self.monitor = MemoryMonitor(
            rss_limit_bytes,
            sampler=lambda: self.current_rss,
        )
        self.rng = random.Random(seed)
        self.shedder = TieredShedder(rng=self.rng)
        self.pressure_at = pressure_at
        self.relief_at = relief_at
        self.recovery_10s_at = relief_at + 10.0
        self.end_at = end_at
        self.current_rss = 0
        self._inflight: list[_Inflight] = []
        self._phases: list[PhaseMetrics] = []
        self.peak_level = Level.NORMAL

    def _phase_name(self, seconds: float) -> str:
        if seconds < self.pressure_at:
            return self.PHASE_BASELINE
        if seconds < self.relief_at:
            return self.PHASE_PRESSURE
        if seconds < self.recovery_10s_at:
            return self.PHASE_RECOVERY_10S
        return self.PHASE_RECOVERY

    def _metrics(self, seconds: float) -> PhaseMetrics:
        name = self._phase_name(seconds)
        if not self._phases or self._phases[-1].name != name:
            boundaries = {
                "baseline": (0.0, self.pressure_at),
                "pressure": (self.pressure_at, self.relief_at),
                "recovery_10s": (self.relief_at, self.recovery_10s_at),
                "recovery": (self.recovery_10s_at, self.end_at),
            }
            start, end = boundaries[name]
            self._phases.append(PhaseMetrics(name, start, end))
        return self._phases[-1]

    def _inflight_bytes(self) -> int:
        return sum(item.memory_bytes for item in self._inflight)

    # Resident cache budget as a fraction of the base budget, per level.
    CACHE_BUDGET_FRACTIONS = {
        Level.NORMAL: 1.0,
        Level.ELEVATED: 0.85,
        Level.HIGH: 0.65,
        Level.CRITICAL: 0.45,
    }

    def _apply_cache_budget(self, level: Level) -> None:
        fraction = self.CACHE_BUDGET_FRACTIONS[level]
        self.cache.set_budget(int(self.cache.base_max_bytes * fraction))

    def _projected_rss(self, seconds: float, request_bytes: int, entry_bytes: int) -> int:
        """RSS after admitting a request, accounting for cache-budget eviction."""

        cache_headroom = max(0, self.cache.max_bytes - self.cache.used_bytes)
        cache_delta = min(entry_bytes, cache_headroom)
        return (
            self.driver.external_bytes(seconds)
            + self.cache.used_bytes
            + self._inflight_bytes()
            + request_bytes
            + cache_delta
        )

    def run(self) -> list[PhaseMetrics]:
        ticks = int(self.end_at / TICK_SECONDS)
        previous_level = Level.NORMAL
        for tick in range(ticks):
            seconds = tick * TICK_SECONDS
            metrics = self._metrics(seconds)

            completed = [item for item in self._inflight if item.ready_tick <= tick]
            for item in completed:
                self._inflight.remove(item)
                self.current_rss -= item.memory_bytes
                metrics.succeeded[item.priority] += 1

            # Sample RSS before relief actions so the monitor sees real pressure.
            self.current_rss = (
                self.driver.external_bytes(seconds)
                + self.cache.used_bytes
                + self._inflight_bytes()
            )
            new_level = self.monitor.sample()
            self.peak_level = max(self.peak_level, new_level)
            if new_level != previous_level:
                self.shedder.on_level(new_level)
                self._apply_cache_budget(new_level)
                previous_level = new_level

            self.shedder.advance(TICK_SECONDS)
            for _ in range(self.workload.requests_per_tick(self.rng)):
                priority, key_index = self.workload.draw(self.rng)
                key = BoundedLRUCache.priority_hot_key(priority, key_index)
                if priority == Priority.CRITICAL:
                    self.cache.mark_protected(key)

                request_bytes = max(
                    4096,
                    int(
                        self.rng.gauss(
                            self.workload.mean_request_bytes,
                            self.workload.mean_request_bytes * 0.25,
                        )
                    ),
                )
                entry_bytes = max(
                    4096,
                    int(
                        self.rng.gauss(
                            self.workload.mean_request_bytes * 0.5,
                            self.workload.mean_request_bytes * 0.1,
                        )
                    ),
                )

                # Admission gate evaluated before any allocation. Critical
                # traffic gets room by shrinking the cache first.
                projected = self._projected_rss(seconds, request_bytes, entry_bytes)
                headroom_ok = projected <= self.rss_limit_bytes
                if not headroom_ok and priority == Priority.CRITICAL:
                    while (
                        self._projected_rss(seconds, request_bytes, entry_bytes)
                        > self.rss_limit_bytes
                        and self.cache.evict_for_hard_limit()
                    ):
                        pass
                    headroom_ok = (
                        self._projected_rss(seconds, request_bytes, entry_bytes)
                        <= self.rss_limit_bytes
                    )
                if not self.shedder.admit(
                    priority, new_level, headroom_ok=headroom_ok
                ):
                    metrics.rejected[priority] += 1
                    continue

                value = self.cache.get(key)
                if value is None:
                    metrics.cache_misses += 1
                    self.cache.put(key, b"x", entry_bytes)
                else:
                    metrics.cache_hits += 1

                metrics.admitted[priority] += 1
                self.current_rss += request_bytes
                self._inflight.append(
                    _Inflight(priority, tick + 2, request_bytes)
                )

            self.current_rss = (
                self.driver.external_bytes(seconds)
                + self.cache.used_bytes
                + self._inflight_bytes()
            )
            metrics.max_rss_bytes = max(metrics.max_rss_bytes, self.current_rss)
        return self._phases
