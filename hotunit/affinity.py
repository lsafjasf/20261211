"""CPU affinity backends.

The runtime uses real Linux ``sched_setaffinity`` when available.  The
deterministic benchmark can use an in-memory backend so that placement changes
are observable without pinning the benchmark process.
"""

from __future__ import annotations

import os
from dataclasses import dataclass

from .model import CpuMask, HotUnit


class AffinityError(RuntimeError):
    pass


def allowed_cpus() -> CpuMask:
    getter = getattr(os, "sched_getaffinity", None)
    if getter is None:
        return frozenset({0})
    try:
        return frozenset(getter(0))
    except OSError:
        return frozenset({0})


def _normalise(mask: CpuMask) -> CpuMask:
    return frozenset(int(cpu) for cpu in mask)


@dataclass
class SimulatedAffinity:
    """Placement backend used by the deterministic benchmark."""

    permitted: CpuMask

    def set(self, unit: HotUnit, mask: CpuMask) -> None:
        target = _normalise(mask)
        self._validate(target)
        unit.set_cpu_mask(target)

    def get(self, unit: HotUnit) -> CpuMask:
        return unit.cpu_mask

    def _validate(self, mask: CpuMask) -> None:
        if not mask:
            raise AffinityError("cpu mask cannot be empty")
        if not mask <= self.permitted:
            raise AffinityError(f"cpu mask {sorted(mask)} not permitted")

    def choose_target(self, current: CpuMask, prefer: CpuMask | None = None) -> CpuMask:
        if prefer:
            target = _normalise(prefer)
            if target and target <= self.permitted:
                return target
        candidates = sorted(self.permitted - current)
        if candidates:
            return frozenset({candidates[0]})
        return current


class LinuxThreadAffinity:
    """Migrate a concrete Linux thread (its native id is a kernel tid)."""

    def __init__(self, tid: int | None = None) -> None:
        self.tid = tid
        self.permitted = allowed_cpus()
        if not hasattr(os, "sched_setaffinity"):
            raise AffinityError("sched_setaffinity is unavailable")

    def _tid(self) -> int:
        return 0 if self.tid is None else self.tid

    def set(self, unit: HotUnit, mask: CpuMask) -> None:
        target = _normalise(mask)
        if not target:
            raise AffinityError("cpu mask cannot be empty")
        if not target <= self.permitted:
            raise AffinityError(f"cpu mask {sorted(target)} not permitted")
        try:
            os.sched_setaffinity(self._tid(), set(target))
        except OSError as exc:
            raise AffinityError(str(exc)) from exc
        self.verify(unit, target)

    def get(self, unit: HotUnit) -> CpuMask:
        try:
            return frozenset(os.sched_getaffinity(self._tid()))
        except OSError as exc:
            raise AffinityError(str(exc)) from exc

    def verify(self, unit: HotUnit, mask: CpuMask) -> None:
        observed = self.get(unit)
        if observed != _normalise(mask):
            raise AffinityError(f"affinity readback {sorted(observed)} != {sorted(mask)}")


def measure_sched_cpu_ms(iterations: int = 2000) -> float | None:
    """Measure real affinity syscall CPU cost, if this host supports it.

    Returns milliseconds per set+readback pair.  ``None`` means unavailable;
    callers should fall back to the documented model.
    """

    if not hasattr(os, "sched_getaffinity") or not hasattr(os, "sched_setaffinity"):
        return None
    cpus = sorted(allowed_cpus())
    if len(cpus) < 2:
        return None
    original = frozenset(os.sched_getaffinity(0))
    cpu_start = _process_cpu_seconds()
    try:
        for index in range(iterations):
            os.sched_setaffinity(0, {cpus[index % len(cpus)]})
            os.sched_getaffinity(0)
    finally:
        os.sched_setaffinity(0, set(original))
    elapsed_cpu = _process_cpu_seconds() - cpu_start
    if elapsed_cpu <= 0:
        return None
    return elapsed_cpu * 1000.0 / iterations


def _process_cpu_seconds() -> float:
    times = os.times()
    return times.user + times.system
