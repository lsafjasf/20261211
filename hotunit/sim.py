"""Deterministic hot-unit traffic replay with identity-aware migrations."""

from __future__ import annotations

import gc
import heapq
import math
import os
import random
import time
from dataclasses import dataclass, field

from .affinity import SimulatedAffinity, allowed_cpus
from .migrator import AffinityMigrator, MigrationConfig
from .model import CacheShard, ExecutionHub, HotUnit


@dataclass(slots=True)
class Scenario:
    duration_s: float = 120.0
    rate_per_s: float = 1000.0
    units: int = 8
    sessions_per_unit: int = 32
    service_median_ms: float = 4.0
    service_sigma: float = 0.55
    cpu_fraction: float = 0.60
    migration_interval_s: float = 10.0
    seed: int = 20261211


@dataclass(slots=True)
class Request:
    request_id: int
    session_id: str
    unit_id: str
    arrival_s: float
    service_ms: float
    cache_key: str


@dataclass(slots=True)
class RunMetrics:
    name: str
    requests: int
    p50_ms: float
    p99_ms: float
    request_cpu_ms: float
    elapsed_cpu_ms: float
    migrations_requested: int = 0
    migrations_succeeded: int = 0
    max_defer_s: float = 0.0
    migration_cpu_ms: float = 0.0
    identity_mismatches: int = 0
    request_failures: int = 0
    rss_before_bytes: int = 0
    rss_after_bytes: int = 0
    latencies_ms: list[float] = field(default_factory=list, repr=False)

    @property
    def success_ratio(self) -> float:
        if self.migrations_requested == 0:
            return 1.0
        return self.migrations_succeeded / self.migrations_requested

    @property
    def rss_growth_bytes(self) -> int:
        return max(0, self.rss_after_bytes - self.rss_before_bytes)


def build_hub(scenario: Scenario, permitted: frozenset[int] | None = None) -> ExecutionHub:
    cpus = sorted(permitted or allowed_cpus())
    if not cpus:
        cpus = [0]
    units: list[HotUnit] = []
    for index in range(scenario.units):
        cpu = cpus[index % len(cpus)]
        shard = CacheShard(
            shard_id=f"cache-{index:02d}",
            owner_unit_id=f"unit-{index:02d}",
            ownership_token=f"owner-token-{index:02d}",
        )
        units.append(HotUnit(
            unit_id=f"unit-{index:02d}",
            cpu_mask=frozenset({cpu}),
            cache=shard,
        ))
    hub = ExecutionHub(units)
    hub.bind_sessions_balanced(scenario.sessions_per_unit)
    for session in hub.sessions.values():
        shard = hub.units[session.unit_id].cache
        for slot in range(8):
            shard.store(session.unit_id, f"{session.session_id}:{slot}", slot)
    return hub


def _service_ms(rng: random.Random, scenario: Scenario) -> float:
    value = rng.lognormvariate(
        math.log(scenario.service_median_ms), scenario.service_sigma)
    return min(40.0, max(0.8, value))


def _percentile(sorted_values: list[float], fraction: float) -> float:
    if not sorted_values:
        return 0.0
    index = min(len(sorted_values) - 1,
                max(0, math.ceil(fraction * len(sorted_values)) - 1))
    return sorted_values[index]


def read_vm_rss_bytes() -> int:
    try:
        with open("/proc/self/status", encoding="ascii") as handle:
            for line in handle:
                if line.startswith("VmRSS:"):
                    return int(line.split()[1]) * 1024
    except OSError:
        pass
    try:
        import resource
        return int(resource.getrusage(resource.RUSAGE_SELF).ru_maxrss) * 1024
    except ImportError:
        return 0


def _target_for(unit_id: str, hub: ExecutionHub, cpus: list[int]) -> frozenset[int]:
    unit_index = sorted(hub.units).index(unit_id)
    current = next(iter(hub.units[unit_id].cpu_mask), cpus[unit_index % len(cpus)])
    candidates = [cpu for cpu in cpus if cpu != current]
    if not candidates:
        return frozenset({current})
    return frozenset({candidates[unit_index % len(candidates)]})


def run_scenario(
    scenario: Scenario,
    with_migrations: bool,
    permitted: frozenset[int] | None = None,
    config: MigrationConfig | None = None,
) -> RunMetrics:
    """Replay one workload; the same seed gives byte-identical arrivals."""

    rng = random.Random(scenario.seed)
    cpus = sorted(permitted or allowed_cpus() or {0})
    hub = build_hub(scenario, frozenset(cpus))
    rss_before = read_vm_rss_bytes()
    process_cpu_start = time.process_time()
    backend = SimulatedAffinity(frozenset(cpus))
    now_holder = [0.0]
    migrator = None
    if with_migrations:
        migrator = AffinityMigrator(
            hub, backend, config=config or MigrationConfig(), clock=lambda: now_holder[0]
        )

    queues: dict[str, list[Request]] = {unit_id: [] for unit_id in hub.units}
    session_pool = list(hub.sessions.values())
    latencies: list[float] = []
    request_cpu_ms = 0.0
    failures = 0
    seq = 0
    events: list[tuple[float, int, str, object]] = []

    def schedule(time_s: float, kind: str, payload: object) -> None:
        nonlocal seq
        seq += 1
        heapq.heappush(events, (time_s, seq, kind, payload))

    def start_request(unit: HotUnit, request: Request, time_s: float) -> None:
        unit.in_flight = 1
        unit.queue_depth = len(queues[unit.unit_id])
        finish = time_s + request.service_ms / 1000.0
        schedule(finish, "completion", (request, unit.unit_id))

    next_arrival = 0.0
    while next_arrival <= scenario.duration_s:
        schedule(next_arrival, "arrival", None)
        next_arrival += rng.expovariate(scenario.rate_per_s)
    tick = scenario.migration_interval_s
    while tick <= scenario.duration_s:
        schedule(tick, "migration_tick", None)
        tick += scenario.migration_interval_s

    arrival_index = 0
    hard_stop = scenario.duration_s + max(61.0, scenario.migration_interval_s * 2)
    while events:
        time_s, _, kind, payload = heapq.heappop(events)
        if time_s > hard_stop:
            break
        now_holder[0] = time_s

        if kind == "arrival":
            session = rng.choice(session_pool)
            unit = hub.units[session.unit_id]
            slot = rng.randrange(8)
            request = Request(
                request_id=arrival_index,
                session_id=session.session_id,
                unit_id=unit.unit_id,
                arrival_s=time_s,
                service_ms=_service_ms(rng, scenario),
                cache_key=f"{session.session_id}:{slot}",
            )
            arrival_index += 1
            try:
                hub.touch(request.session_id, request.cache_key)
            except Exception:
                failures += 1
            if unit.in_flight == 0 and not unit.draining and time_s >= unit.ready_at:
                start_request(unit, request, time_s)
            else:
                queues[unit.unit_id].append(request)
                unit.queue_depth = len(queues[unit.unit_id])

        elif kind == "completion":
            request, unit_id = payload
            unit = hub.units[unit_id]
            latency = (time_s - request.arrival_s) * 1000.0
            latencies.append(latency)
            request_cpu_ms += request.service_ms * scenario.cpu_fraction
            unit.in_flight = 0
            unit.served += 1
            if migrator is not None:
                migrator.process(time_s)
            if not unit.draining and queues[unit_id]:
                following = queues[unit_id].pop(0)
                unit.queue_depth = len(queues[unit_id])
                start_request(unit, following, max(time_s, unit.ready_at))

        elif kind == "migration_tick" and migrator is not None:
            for unit_id in hub.units:
                if any(p.unit_id == unit_id for p in migrator.pending):
                    continue
                target = _target_for(unit_id, hub, cpus)
                migrator.request(unit_id, target, requested_at=time_s)
            migrator.process(time_s)

        if migrator is not None:
            migrator.process(time_s)

    sorted_latencies = sorted(latencies)
    process_cpu_ms = (time.process_time() - process_cpu_start) * 1000.0
    rss_after = read_vm_rss_bytes()
    metrics = RunMetrics(
        name="migration" if with_migrations else "baseline",
        requests=len(latencies),
        p50_ms=_percentile(sorted_latencies, 0.50),
        p99_ms=_percentile(sorted_latencies, 0.99),
        request_cpu_ms=request_cpu_ms,
        elapsed_cpu_ms=process_cpu_ms,
        identity_mismatches=migrator.stats.identity_mismatches if migrator else 0,
        request_failures=failures,
        rss_before_bytes=rss_before,
        rss_after_bytes=rss_after,
        latencies_ms=sorted_latencies,
    )
    if migrator is not None:
        metrics.migrations_requested = migrator.stats.requested
        metrics.migrations_succeeded = migrator.stats.succeeded
        metrics.max_defer_s = migrator.stats.max_defer_s
        metrics.migration_cpu_ms = migrator.stats.total_cpu_ms
    return metrics
