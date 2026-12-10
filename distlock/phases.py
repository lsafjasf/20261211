"""Namespace migration phase state machine.

Phases, per namespace:

* ``OLD``       - all traffic served by the legacy backend.
* ``PREPARE``   - still legacy-served, but new leases are TTL-capped so the
                  later drain stays inside the cutover budget.
* ``MIGRATING`` - legacy backend frozen (no new grants); callers wait for the
                  flip. No backend grants the lock until outstanding legacy
                  leases reach zero.
* ``NEW``       - all traffic served by the replacement backend.

The same resource can therefore never be granted on both backends at once.
"""

from __future__ import annotations

import threading
from dataclasses import dataclass
from enum import Enum
from typing import Dict, Optional

from .clock import Clock, SystemClock
from .errors import IllegalPhaseTransition


class NamespacePhase(str, Enum):
    OLD = "old"
    PREPARE = "prepare"
    MIGRATING = "migrating"
    NEW = "new"


ALLOWED_TRANSITIONS = {
    NamespacePhase.OLD: {NamespacePhase.PREPARE},
    NamespacePhase.PREPARE: {NamespacePhase.MIGRATING, NamespacePhase.OLD},
    NamespacePhase.MIGRATING: {NamespacePhase.NEW, NamespacePhase.PREPARE},
    NamespacePhase.NEW: set(),
}


@dataclass(frozen=True)
class PhaseRecord:
    namespace: str
    phase: NamespacePhase
    version: int


class PhaseStore:
    """In-memory, thread-safe phase store.

    In production this would be backed by a strongly consistent config store
    (etcd transaction / ZooKeeper znode / a config DB with row versioning);
    the compare-and-set semantics below are the required contract.
    """

    def __init__(self, clock: Optional[Clock] = None) -> None:
        self._clock = clock or SystemClock()
        self._cond = threading.Condition()
        self._records: Dict[str, PhaseRecord] = {}

    def get(self, namespace: str) -> PhaseRecord:
        with self._cond:
            record = self._records.get(namespace)
            if record is None:
                record = PhaseRecord(namespace, NamespacePhase.OLD, 0)
                self._records[namespace] = record
            return record

    def transition(
        self,
        namespace: str,
        target: NamespacePhase,
        expected_version: Optional[int] = None,
    ) -> PhaseRecord:
        with self._cond:
            current = self.get(namespace)
            if expected_version is not None and current.version != expected_version:
                raise IllegalPhaseTransition(
                    f"version conflict for {namespace!r}: "
                    f"expected {expected_version}, found {current.version}"
                )
            if target is not current.phase and target not in ALLOWED_TRANSITIONS[current.phase]:
                raise IllegalPhaseTransition(
                    f"{namespace!r}: {current.phase.value} -> {target.value} is not allowed"
                )
            if target is current.phase:
                return current
            record = PhaseRecord(namespace, target, current.version + 1)
            self._records[namespace] = record
            self._cond.notify_all()
            return record

    def wait_until_not(
        self,
        namespace: str,
        blocked_phase: NamespacePhase,
        timeout: Optional[float],
        poll_interval: float,
    ) -> PhaseRecord:
        """Wait until the namespace leaves ``blocked_phase`` or timeout."""
        deadline = None if timeout is None else self._clock.now() + timeout
        with self._cond:
            while self.get(namespace).phase is blocked_phase:
                if deadline is not None and self._clock.now() >= deadline:
                    return self.get(namespace)
                remaining = None
                if deadline is not None:
                    remaining = max(0.0, deadline - self._clock.now())
                self._cond.wait(
                    timeout=poll_interval
                    if remaining is None
                    else min(poll_interval, remaining)
                )
            return self.get(namespace)
