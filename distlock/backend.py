"""Lock-backend abstraction and an in-memory reference backend.

A real deployment would swap :class:`InMemoryLockBackend` for Redis / etcd /
ZooKeeper adapters implementing the same interface. The migration machinery
only depends on this interface, so backend replacement is namespace-local.
"""

from __future__ import annotations

import threading
import uuid
from dataclasses import dataclass
from typing import Dict, Optional, Tuple

from .clock import Clock, SystemClock
from .errors import BackendDecommissioned, BackendFrozen, LockContended

ResourceKey = Tuple[str, str]


@dataclass(frozen=True)
class StoredLease:
    lease_id: str
    fencing_token: int
    owner: str
    expires_at: float


class LockBackend:
    """Interface every concrete lock backend must implement."""

    name = "base"

    def try_acquire(self, namespace, resource, owner, ttl, fencing_token):
        raise NotImplementedError

    def renew(self, namespace, resource, lease_id, ttl):
        raise NotImplementedError

    def release(self, namespace, resource, lease_id):
        raise NotImplementedError

    def current_lease(self, namespace, resource):
        raise NotImplementedError

    def outstanding(self, namespace=None):
        raise NotImplementedError

    def freeze_namespace(self, namespace):
        raise NotImplementedError

    def unfreeze_namespace(self, namespace):
        raise NotImplementedError

    def decommission_namespace(self, namespace):
        raise NotImplementedError

    def wait_drained(self, namespace, timeout, poll_interval):
        raise NotImplementedError


class InMemoryLockBackend(LockBackend):
    """Thread-safe backend used as reference implementation and in tests."""

    def __init__(self, name, clock=None):
        self.name = name
        self._clock = clock or SystemClock()
        self._lock = threading.RLock()
        self._cond = threading.Condition(self._lock)
        self._leases = {}
        self._frozen = set()
        self._decommissioned = set()

    def _live(self, key):
        lease = self._leases.get(key)
        if lease is None:
            return None
        if lease.expires_at <= self._clock.now():
            del self._leases[key]
            self._cond.notify_all()
            return None
        return lease

    def try_acquire(self, namespace, resource, owner, ttl, fencing_token):
        if ttl <= 0:
            raise ValueError("ttl must be positive")
        key = (namespace, resource)
        with self._cond:
            if namespace in self._decommissioned:
                raise BackendDecommissioned(
                    f"{self.name}: namespace {namespace!r} decommissioned"
                )
            if namespace in self._frozen:
                raise BackendFrozen(
                    f"{self.name}: namespace {namespace!r} is frozen"
                )
            if self._live(key) is not None:
                raise LockContended(f"{namespace}/{resource} is already held")
            lease = StoredLease(
                lease_id=uuid.uuid4().hex,
                fencing_token=fencing_token,
                owner=owner,
                expires_at=self._clock.now() + ttl,
            )
            self._leases[key] = lease
            return lease

    def renew(self, namespace, resource, lease_id, ttl):
        key = (namespace, resource)
        with self._cond:
            lease = self._live(key)
            if lease is None or lease.lease_id != lease_id:
                return False
            self._leases[key] = StoredLease(
                lease_id=lease.lease_id,
                fencing_token=lease.fencing_token,
                owner=lease.owner,
                expires_at=self._clock.now() + ttl,
            )
            return True

    def release(self, namespace, resource, lease_id):
        key = (namespace, resource)
        with self._cond:
            lease = self._live(key)
            if lease is not None and lease.lease_id == lease_id:
                del self._leases[key]
                self._cond.notify_all()

    def current_lease(self, namespace, resource):
        with self._cond:
            return self._live((namespace, resource))

    def _live_ns_count(self, namespace):
        return sum(
            1
            for key in list(self._leases.keys())
            if key[0] == namespace and self._live(key) is not None
        )

    def outstanding(self, namespace=None):
        with self._cond:
            if namespace is None:
                return sum(
                    1
                    for key in list(self._leases.keys())
                    if self._live(key) is not None
                )
            return self._live_ns_count(namespace)

    def freeze_namespace(self, namespace):
        with self._cond:
            self._frozen.add(namespace)

    def unfreeze_namespace(self, namespace):
        with self._cond:
            self._frozen.discard(namespace)

    def decommission_namespace(self, namespace):
        with self._cond:
            if self._live_ns_count(namespace) != 0:
                raise RuntimeError(
                    f"cannot decommission {namespace!r} on {self.name}: "
                    "outstanding leases remain"
                )
            self._frozen.discard(namespace)
            self._decommissioned.add(namespace)

    def wait_drained(self, namespace, timeout, poll_interval):
        deadline = None if timeout is None else self._clock.now() + timeout
        with self._cond:
            while self._live_ns_count(namespace) != 0:
                if deadline is not None and self._clock.now() >= deadline:
                    return self._live_ns_count(namespace) == 0
                remaining = None
                if deadline is not None:
                    remaining = max(0.0, deadline - self._clock.now())
                self._cond.wait(
                    timeout=poll_interval
                    if remaining is None
                    else min(poll_interval, remaining)
                )
            return True
