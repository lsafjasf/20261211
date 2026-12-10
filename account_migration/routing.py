"""Account route pinning, a serialized migration slot and the write buffer."""

from __future__ import annotations

import threading
import uuid
from dataclasses import dataclass, field

from .store import AccountStore


class MigrationBusy(RuntimeError):
    """Only one account switchover may be active at a time."""


class StaleRoute(RuntimeError):
    """A route flip used an obsolete revision."""


@dataclass(frozen=True)
class RouteView:
    store: AccountStore
    revision: int
    store_name: str


class RouteTable:
    """Account-to-store mapping with revision-based compare-and-swap flips."""

    def __init__(self) -> None:
        self._lock = threading.RLock()
        self._stores: dict[str, AccountStore] = {}
        self._revisions: dict[str, int] = {}

    def register(self, account_id: str, store: AccountStore) -> RouteView:
        if not account_id:
            raise ValueError("account_id is required")
        with self._lock:
            self._stores[account_id] = store
            self._revisions.setdefault(account_id, 0)
            return RouteView(store, self._revisions[account_id], store.name)

    def resolve(self, account_id: str) -> RouteView:
        with self._lock:
            try:
                store = self._stores[account_id]
            except KeyError as exc:
                raise KeyError(f"unknown account route: {account_id}") from exc
            return RouteView(store, self._revisions[account_id], store.name)

    def flip(
        self,
        account_id: str,
        target: AccountStore,
        expected_revision: int,
    ) -> RouteView:
        with self._lock:
            current = self._revisions.get(account_id)
            if current is None:
                raise KeyError(f"unknown account route: {account_id}")
            if current != expected_revision:
                raise StaleRoute(
                    f"route moved from revision {expected_revision} "
                    f"to {current}"
                )
            self._stores[account_id] = target
            self._revisions[account_id] = current + 1
            return RouteView(target, current + 1, target.name)


class MigrationSlot:
    """Process-local lock mirroring the production control-plane lease."""

    def __init__(self) -> None:
        self._lock = threading.Lock()
        self._token: str | None = None
        self._account_id: str | None = None

    @property
    def active_account(self) -> str | None:
        with self._lock:
            return self._account_id

    def acquire(self, account_id: str) -> str:
        with self._lock:
            if self._token is not None:
                raise MigrationBusy(
                    f"account {self._account_id!r} is already migrating"
                )
            token = uuid.uuid4().hex
            self._token = token
            self._account_id = account_id
            return token

    def release(self, token: str) -> None:
        with self._lock:
            if token != self._token:
                raise ValueError("migration token is not current")
            self._token = None
            self._account_id = None


@dataclass(frozen=True)
class PendingWrite:
    operation_id: str
    account_id: str
    key: str
    body: bytes
    version: int
    enqueued_at: float


@dataclass
class AccountWriteBuffer:
    """Durable-in-production queue represented in memory for the reference flow."""

    max_bytes: int
    _writes: list[PendingWrite] = field(default_factory=list)

    @property
    def writes(self) -> tuple[PendingWrite, ...]:
        return tuple(self._writes)

    @property
    def total_bytes(self) -> int:
        return sum(len(write.body) for write in self._writes)

    def append(self, write: PendingWrite) -> None:
        if self.total_bytes + len(write.body) > self.max_bytes:
            raise BufferError("write buffer would exceed its storage budget")
        self._writes.append(write)

    def drain(self) -> tuple[PendingWrite, ...]:
        drained = tuple(self._writes)
        self._writes.clear()
        return drained
