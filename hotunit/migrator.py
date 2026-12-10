"""Runtime CPU-affinity migration with a bounded, identity-safe handoff."""

from __future__ import annotations

import time
from dataclasses import dataclass, field

from .affinity import AffinityError, SimulatedAffinity
from .model import CpuMask, ExecutionHub, HotUnit


class IdentityError(RuntimeError):
    """Raised when a migration would change session or cache ownership."""


@dataclass(slots=True)
class MigrationConfig:
    max_defer_s: float = 60.0
    drain_tail_ms: float = 5.0
    handoff_cpu_ms: float = 3.0
    max_attempts: int = 3
    result_capacity: int = 128


@dataclass(slots=True)
class MigrationRequest:
    request_id: int
    unit_id: str
    target_mask: CpuMask | None
    requested_at: float
    deadline: float
    attempts: int = 0
    forced: bool = False


@dataclass(slots=True)
class MigrationResult:
    request_id: int
    unit_id: str
    old_mask: CpuMask
    new_mask: CpuMask
    requested_at: float
    switched_at: float
    defer_s: float
    handoff_ms: float
    cpu_ms: float
    attempts: int
    identity_ok: bool
    verified: bool


@dataclass(slots=True)
class MigrationStats:
    requested: int = 0
    succeeded: int = 0
    failed: int = 0
    identity_mismatches: int = 0
    max_defer_s: float = 0.0
    max_handoff_ms: float = 0.0
    total_cpu_ms: float = 0.0
    total_attempts: int = 0

    @property
    def success_ratio(self) -> float:
        if self.requested == 0:
            return 1.0
        return self.succeeded / self.requested


class AffinityMigrator:
    """Serialises per-unit placement changes and preserves logical identity."""

    def __init__(
        self,
        hub: ExecutionHub,
        backend,
        config: MigrationConfig | None = None,
        clock=time.monotonic,
        cpu_clock=time.process_time,
    ) -> None:
        self.hub = hub
        self.backend = backend
        self.config = config or MigrationConfig()
        self.clock = clock
        self.cpu_clock = cpu_clock
        self.stats = MigrationStats()
        self._pending: list[MigrationRequest] = []
        self._next_id = 1
        self._recent: list[MigrationResult] = []

    def request(
        self,
        unit_id: str,
        target_mask: CpuMask | None = None,
        requested_at: float | None = None,
    ) -> MigrationRequest:
        if unit_id not in self.hub.units:
            raise KeyError(f"unknown hot unit {unit_id}")
        now = self.clock() if requested_at is None else requested_at
        request = MigrationRequest(
            request_id=self._next_id,
            unit_id=unit_id,
            target_mask=frozenset(target_mask) if target_mask else None,
            requested_at=now,
            deadline=now + self.config.max_defer_s,
        )
        self._next_id += 1
        self._pending.append(request)
        self.stats.requested += 1
        return request

    @property
    def pending(self) -> tuple[MigrationRequest, ...]:
        return tuple(self._pending)

    @property
    def recent(self) -> tuple[MigrationResult, ...]:
        return tuple(self._recent)

    def process(self, now: float | None = None) -> list[MigrationResult]:
        """Advance pending migrations at the supplied simulated time."""

        moment = self.clock() if now is None else now
        completed: list[MigrationResult] = []
        keep: list[MigrationRequest] = []
        for request in self._pending:
            unit = self.hub.units[request.unit_id]
            ready = unit.in_flight == 0 and unit.queue_depth == 0
            deadline_reached = moment >= request.deadline
            if not ready and not (deadline_reached and unit.in_flight == 0):
                if deadline_reached:
                    request.forced = True
                    unit.draining = True
                keep.append(request)
                continue
            result = self._attempt(request, unit, moment)
            completed.append(result)
            if not result.verified:
                if request.attempts < self.config.max_attempts:
                    keep.append(request)
                else:
                    self.stats.failed += 1
        self._pending = keep
        return completed

    def _attempt(
        self, request: MigrationRequest, unit: HotUnit, now: float
    ) -> MigrationResult:
        request.attempts += 1
        self.stats.total_attempts += 1
        old_mask = self.backend.get(unit)
        identity_before = self.hub.identity_snapshot(unit.unit_id)
        target = self._resolve_target(unit, old_mask, request.target_mask)
        cpu_start = self.cpu_clock()
        unit.draining = True
        try:
            self.backend.set(unit, target)
            observed = self.backend.get(unit)
            if observed != target:
                raise AffinityError(
                    f"readback {sorted(observed)} != {sorted(target)}")
            identity_ok = self.hub.identity_unchanged(unit.unit_id, identity_before)
            if not identity_ok:
                self.stats.identity_mismatches += 1
                raise IdentityError("session or cache ownership changed")
        except (AffinityError, IdentityError):
            try:
                self.backend.set(unit, old_mask)
            except AffinityError:
                pass
            unit.draining = False
            return MigrationResult(
                request_id=request.request_id,
                unit_id=unit.unit_id,
                old_mask=old_mask,
                new_mask=old_mask,
                requested_at=request.requested_at,
                switched_at=now,
                defer_s=max(0.0, now - request.requested_at),
                handoff_ms=0.0,
                cpu_ms=self.config.handoff_cpu_ms,
                attempts=request.attempts,
                identity_ok=False,
                verified=False,
            )

        handoff_ms = self.config.drain_tail_ms
        cpu_ms = max(
            self.config.handoff_cpu_ms,
            (self.cpu_clock() - cpu_start) * 1000.0,
        )
        unit.ready_at = max(unit.ready_at, now + handoff_ms / 1000.0)
        unit.draining = False
        unit.placement_epoch += 1
        result = MigrationResult(
            request_id=request.request_id,
            unit_id=unit.unit_id,
            old_mask=old_mask,
            new_mask=target,
            requested_at=request.requested_at,
            switched_at=now,
            defer_s=max(0.0, now - request.requested_at),
            handoff_ms=handoff_ms,
            cpu_ms=cpu_ms,
            attempts=request.attempts,
            identity_ok=True,
            verified=True,
        )
        self._record(unit, result)
        return result

    def _resolve_target(
        self, unit: HotUnit, current: CpuMask, requested: CpuMask | None
    ) -> CpuMask:
        chooser = getattr(self.backend, "choose_target", None)
        if chooser is not None:
            target = chooser(current, requested)
        else:
            target = frozenset(requested) if requested else current
        if not target:
            target = current
        return target

    def _record(self, unit: HotUnit, result: MigrationResult) -> None:
        self.stats.succeeded += 1
        self.stats.max_defer_s = max(self.stats.max_defer_s, result.defer_s)
        self.stats.max_handoff_ms = max(self.stats.max_handoff_ms, result.handoff_ms)
        self.stats.total_cpu_ms += result.cpu_ms
        self._recent.append(result)
        if len(self._recent) > self.config.result_capacity:
            del self._recent[: len(self._recent) - self.config.result_capacity]
        unit.draining = False


def simulated_backend(allowed: CpuMask) -> SimulatedAffinity:
    return SimulatedAffinity(allowed)
