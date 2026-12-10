"""Orchestrates per-namespace migration from the legacy to the new backend.

Safety protocol (per namespace):

1. OLD -> PREPARE: legacy keeps serving, but every new lease is TTL-capped so
   the later drain is bounded.
2. PREPARE -> MIGRATING: legacy backend is frozen and stops granting new
   locks. Callers block on the phase instead of double-acquiring.
3. Drain: wait until the legacy backend holds zero live leases for the
   namespace. This is the mutual-exclusion guarantee point.
4. MIGRATING -> NEW: only now does the replacement backend grant, and the
   10-minute legacy retention clock starts.
5. After retention: the legacy namespace is decommissioned. Retained until
   then for observability and safe release of in-flight legacy leases.

If drain exceeds the cutover budget, the namespace rolls back to PREPARE and
the legacy backend is unfrozen: availability over completing the cutover,
with mutual exclusion never violated.
"""

from __future__ import annotations

import threading
from dataclasses import dataclass
from typing import Optional

from .clock import Clock, SystemClock
from .errors import CutoverTimeout
from .manager import DistributedLockManager
from .phases import NamespacePhase


@dataclass(frozen=True)
class MigrationResult:
    namespace: str
    cutover_seconds: float
    drained_at: float
    retention_until: float


class MigrationCoordinator:
    def __init__(
        self,
        manager: DistributedLockManager,
        cutover_budget: float = 5.0,
        prepare_seconds: float = 2.0,
        retention_seconds: float = 600.0,
        drain_poll_interval: float = 0.005,
        clock: Optional[Clock] = None,
    ) -> None:
        self._manager = manager
        self._clock = clock or manager._clock
        self.cutover_budget = cutover_budget
        self.prepare_seconds = prepare_seconds
        self.retention_seconds = retention_seconds
        self._drain_poll_interval = drain_poll_interval
        self._retention = {}
        self._retention_lock = threading.Lock()
        self._reaper_stop = threading.Event()
        self._reaper: Optional[threading.Thread] = None

    def begin_prepare(self, namespace: str) -> None:
        self._manager.phases.transition(namespace, NamespacePhase.PREPARE)

    def migrate(self, namespace: str) -> MigrationResult:
        """Run the full cutover. Raises CutoverTimeout on rollback."""
        phases = self._manager.phases
        record = phases.get(namespace)
        if record.phase is NamespacePhase.OLD:
            self.begin_prepare(namespace)
            self._clock.sleep(self.prepare_seconds)

        record = phases.transition(namespace, NamespacePhase.MIGRATING)
        cutover_started = self._clock.now()
        self._manager.old_backend.freeze_namespace(namespace)

        drained = self._manager.old_backend.wait_drained(
            namespace,
            timeout=self.cutover_budget,
            poll_interval=self._drain_poll_interval,
        )
        if not drained:
            self._rollback(namespace)
            raise CutoverTimeout(
                f"{namespace!r}: legacy backend did not drain within "
                f"{self.cutover_budget}s; rolled back to PREPARE"
            )

        drained_at = self._clock.now()
        cutover_seconds = drained_at - cutover_started
        phases.transition(
            namespace, NamespacePhase.NEW, expected_version=record.version
        )
        retention_until = drained_at + self.retention_seconds
        with self._retention_lock:
            self._retention[namespace] = retention_until
        return MigrationResult(
            namespace=namespace,
            cutover_seconds=cutover_seconds,
            drained_at=drained_at,
            retention_until=retention_until,
        )

    def _rollback(self, namespace: str) -> None:
        phases = self._manager.phases
        record = phases.get(namespace)
        if record.phase is NamespacePhase.MIGRATING:
            phases.transition(namespace, NamespacePhase.PREPARE)
        self._manager.old_backend.unfreeze_namespace(namespace)

    def retention_deadline(self, namespace: str) -> Optional[float]:
        with self._retention_lock:
            return self._retention.get(namespace)

    def reap_expired(self) -> list[str]:
        """Decommission legacy namespaces whose retention window elapsed."""
        now = self._clock.now()
        reaped = []
        with self._retention_lock:
            due = [ns for ns, until in self._retention.items() if until <= now]
            for namespace in due:
                del self._retention[namespace]
        for namespace in due:
            self._manager.old_backend.decommission_namespace(namespace)
            reaped.append(namespace)
        return reaped

    def start_reaper(self, interval: float = 1.0) -> None:
        if self._reaper is not None and self._reaper.is_alive():
            return
        self._reaper_stop.clear()

        def loop():
            while not self._reaper_stop.wait(interval):
                self.reap_expired()

        self._reaper = threading.Thread(
            target=loop, name="distlock-retention-reaper", daemon=True
        )
        self._reaper.start()

    def stop_reaper(self) -> None:
        self._reaper_stop.set()
        if self._reaper is not None:
            self._reaper.join(timeout=2.0)
            self._reaper = None
