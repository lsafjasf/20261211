from __future__ import annotations

import random
from dataclasses import dataclass, field


@dataclass(frozen=True, slots=True)
class PathLoad:
    name: str
    arrival_rate_per_s: float
    normal_hold_min_ms: float
    normal_hold_max_ms: float
    post_lock_work_ms: float = 2.0


@dataclass(frozen=True, slots=True)
class FaultPlan:
    path: str
    start_ms: float = 3_000.0
    duration_ms: float = 9_000.0
    long_interval_min_ms: float = 850.0
    long_interval_max_ms: float = 1_650.0
    long_hold_min_ms: float = 130.0
    long_hold_max_ms: float = 560.0
    first_long_delay_ms: float = 0.0


@dataclass(frozen=True, slots=True)
class ScenarioPlan:
    uid: str
    seed: int
    duration_ms: float = 17_000.0
    paths: tuple[PathLoad, ...] = field(default_factory=tuple)
    fault: FaultPlan | None = None
    eval_interval_ms: float = 250.0
    drain_ms: float = 4_000.0


@dataclass(frozen=True, slots=True)
class RequestSpec:
    request_id: str
    path: str
    arrival_ms: float
    hold_ms: float
    work_ms: float
    long_hold: bool = False
    episode_id: int = -1


DEFAULT_PATHS: tuple[PathLoad, ...] = (
    PathLoad("path:/api/read", 16.0, 2.0, 8.0, 1.5),
    PathLoad("path:/api/list", 11.0, 4.0, 12.0, 2.5),
    PathLoad("path:/api/profile", 9.0, 2.0, 7.0, 1.0),
    PathLoad("path:/api/order", 8.0, 3.0, 11.0, 3.0),
    PathLoad("path:/api/payment", 6.0, 4.0, 14.0, 4.0),
    PathLoad("path:/api/report", 4.5, 5.0, 16.0, 5.0),
    PathLoad("path:/api/audit", 3.5, 3.0, 10.0, 2.0),
)


def build_requests(plan: ScenarioPlan) -> list[RequestSpec]:
    rng = random.Random(plan.seed)
    specs: list[RequestSpec] = []
    counter = 0
    for load in plan.paths:
        interval_ms = 1_000.0 / max(load.arrival_rate_per_s, 0.01)
        arrival = rng.uniform(0.0, interval_ms)
        while arrival < plan.duration_ms:
            hold = rng.uniform(load.normal_hold_min_ms, load.normal_hold_max_ms)
            work = max(0.0, rng.gauss(load.post_lock_work_ms, 0.6))
            specs.append(
                RequestSpec(
                    request_id=f"req-{counter:06d}",
                    path=load.name,
                    arrival_ms=arrival,
                    hold_ms=hold,
                    work_ms=work,
                )
            )
            counter += 1
            arrival += interval_ms * rng.uniform(0.68, 1.32)

    if plan.fault is not None:
        fault = plan.fault
        episode_end = fault.start_ms + fault.duration_ms
        current = fault.start_ms + fault.first_long_delay_ms
        episode = 0
        while current < episode_end:
            hold = rng.uniform(fault.long_hold_min_ms, fault.long_hold_max_ms)
            specs.append(
                RequestSpec(
                    request_id=f"long-{plan.uid}-{episode:03d}",
                    path=fault.path,
                    arrival_ms=current,
                    hold_ms=hold,
                    work_ms=rng.uniform(1.0, 4.0),
                    long_hold=True,
                    episode_id=episode,
                )
            )
            episode += 1
            current += rng.uniform(
                fault.long_interval_min_ms, fault.long_interval_max_ms
            )

    specs.sort(key=lambda item: (item.arrival_ms, item.request_id))
    return specs


def make_scenario(
    uid: str,
    seed: int,
    *,
    fault_path: str | None = None,
    fault: FaultPlan | None = None,
    duration_ms: float = 17_000.0,
    paths: tuple[PathLoad, ...] = DEFAULT_PATHS,
) -> ScenarioPlan:
    if fault is None and fault_path is None:
        fault_path = DEFAULT_PATHS[3 + (seed % len(DEFAULT_PATHS[3:]))].name
    if fault is None:
        rng = random.Random(seed ^ 0x5F3759DF)
        fault = FaultPlan(
            path=fault_path or DEFAULT_PATHS[3].name,
            start_ms=rng.uniform(2_600.0, 3_800.0),
            duration_ms=rng.uniform(7_500.0, 11_500.0),
            long_interval_min_ms=rng.uniform(700.0, 1_050.0),
            long_interval_max_ms=rng.uniform(1_250.0, 1_900.0),
            long_hold_min_ms=rng.uniform(115.0, 180.0),
            long_hold_max_ms=rng.uniform(420.0, 680.0),
        )
    return ScenarioPlan(uid=uid, seed=seed, duration_ms=duration_ms, paths=paths, fault=fault)
