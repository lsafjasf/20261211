"""Phase-aware distributed lock manager.

Routing rules per namespace phase:

* OLD / PREPARE -> legacy backend (PREPARE caps the TTL of every new lease).
* MIGRATING     -> no backend grants; callers wait for the flip. The legacy
                   backend is also frozen as a defense-in-depth backstop.
* NEW           -> replacement backend.

Blocking acquire retries contention with bounded polling and measures the
full caller-visible wait, which feeds the p99 latency SLO.
"""

from __future__ import annotations

import itertools
import threading
from typing import Optional

from .backend import LockBackend
from .clock import Clock, SystemClock
from .errors import BackendFrozen, LockContended, LockTimeout
from .lease import Lease
from .metrics import Metrics
from .phases import NamespacePhase, PhaseStore


class DistributedLockManager:
    def __init__(
        self,
        old_backend: LockBackend,
        new_backend: LockBackend,
        phase_store: Optional[PhaseStore] = None,
        clock: Optional[Clock] = None,
        metrics: Optional[Metrics] = None,
        retry_interval: float = 0.005,
        phase_poll_interval: float = 0.005,
        prepare_ttl_cap: float = 1.0,
    ) -> None:
        self.old_backend = old_backend
        self.new_backend = new_backend
        self._clock = clock or SystemClock()
        self._phases = phase_store or PhaseStore(self._clock)
        self.metrics = metrics or Metrics()
        self._retry_interval = retry_interval
        self._phase_poll_interval = phase_poll_interval
        self._prepare_ttl_cap = prepare_ttl_cap
        self._token_counter = itertools.count(1)
        self._token_lock = threading.Lock()

    @property
    def phases(self) -> PhaseStore:
        return self._phases

    def _next_token(self) -> int:
        with self._token_lock:
            return next(self._token_counter)

    def _route(self, phase: NamespacePhase):
        if phase in (NamespacePhase.OLD, NamespacePhase.PREPARE):
            return self.old_backend
        if phase is NamespacePhase.NEW:
            return self.new_backend
        return None

    def _effective_ttl(self, ttl: float, phase: NamespacePhase) -> float:
        if phase is NamespacePhase.PREPARE:
            return min(ttl, self._prepare_ttl_cap)
        return ttl

    def acquire(
        self,
        namespace: str,
        resource: str,
        owner: str,
        ttl: float = 10.0,
        block: bool = True,
        timeout: Optional[float] = None,
    ) -> Lease:
        started = self._clock.now()
        deadline = None if timeout is None else started + timeout

        while True:
            record = self._phases.get(namespace)
            phase = record.phase
            if phase is NamespacePhase.MIGRATING:
                record = self._phases.wait_until_not(
                    namespace,
                    NamespacePhase.MIGRATING,
                    timeout=None if deadline is None else deadline - self._clock.now(),
                    poll_interval=self._phase_poll_interval,
                )
                phase = record.phase
                if phase is NamespacePhase.MIGRATING:
                    self.metrics.record_timeout()
                    raise LockTimeout(
                        f"timed out waiting for migration of {namespace!r}"
                    )
                continue

            backend = self._route(phase)
            effective_ttl = self._effective_ttl(ttl, phase)
            try:
                stored = backend.try_acquire(
                    namespace,
                    resource,
                    owner,
                    effective_ttl,
                    self._next_token(),
                )
            except BackendFrozen:
                # Lost a race with the cutover: re-read the phase and wait.
                self.metrics.record_frozen_rejection()
                continue
            except LockContended:
                if not block:
                    raise
                if deadline is not None and self._clock.now() >= deadline:
                    self.metrics.record_timeout()
                    raise LockTimeout(
                        f"timed out acquiring {namespace}/{resource}"
                    ) from None
                self.metrics.record_retry()
                remaining = None
                if deadline is not None:
                    remaining = max(0.0, deadline - self._clock.now())
                self._clock.sleep(
                    self._retry_interval
                    if remaining is None
                    else min(self._retry_interval, remaining)
                )
                continue

            self.metrics.record_grant(backend.name)
            self.metrics.acquire_wait.record(self._clock.now() - started)
            return Lease(
                manager=self,
                namespace=namespace,
                resource=resource,
                lease_id=stored.lease_id,
                fencing_token=stored.fencing_token,
                owner=owner,
                ttl=effective_ttl,
                granted_phase=phase,
                backend=backend,
            )

    def try_acquire(self, namespace: str, resource: str, owner: str, ttl: float = 10.0):
        return self.acquire(namespace, resource, owner, ttl=ttl, block=False)

    def _release(self, lease: Lease) -> None:
        lease._backend.release(lease.namespace, lease.resource, lease.lease_id)

    def current_holder(self, namespace: str, resource: str):
        """Return whichever backend currently holds the resource, if any."""
        for backend in (self.old_backend, self.new_backend):
            lease = backend.current_lease(namespace, resource)
            if lease is not None:
                return backend.name, lease
        return None
