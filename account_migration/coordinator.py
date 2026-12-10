"""Reference state machine for one account's online database switchover."""

from __future__ import annotations

import threading
import time
import uuid
from dataclasses import dataclass, field
from enum import Enum
from typing import Callable

from .model import MigrationReport
from .routing import (
    AccountWriteBuffer,
    MigrationSlot,
    PendingWrite,
    RouteTable,
)
from .store import AccountStore, CrossAccountAccessError, VersionedValue


class MigrationError(RuntimeError):
    """Base class for a switchover that did not commit."""


class StorageBudgetExceeded(MigrationError):
    """The 25% transient-storage envelope would be crossed."""


class DeadlineExceeded(MigrationError):
    """The switchover cannot commit inside its hard deadline."""


class WriteDelayExceeded(MigrationError):
    """The frozen write buffer would exceed five seconds of delay."""


class Phase(str, Enum):
    STREAMING = "streaming"
    FROZEN = "frozen"
    COMMITTED = "committed"
    ABORTED = "aborted"


@dataclass
class _Session:
    account_id: str
    source: AccountStore
    target: AccountStore
    base_revision: int
    account_data_bytes: int
    storage_limit: int
    write_buffer: AccountWriteBuffer
    phase: Phase = Phase.STREAMING
    journal: list[VersionedValue] = field(default_factory=list)
    journal_bytes: int = 0
    target_delta_bytes: int = 0
    peak_overhead_bytes: int = 0
    aborted: bool = False
    write_attempts: int = 0
    write_failures: int = 0

    def overhead_bytes(self) -> int:
        return (
            self.journal_bytes
            + self.target_delta_bytes
            + self.write_buffer.total_bytes
        )

    def reserve(self, incoming_bytes: int) -> None:
        projected = self.overhead_bytes() + incoming_bytes
        if projected > self.storage_limit:
            self.aborted = True
            raise StorageBudgetExceeded(
                f"projected transient storage {projected} exceeds "
                f"{self.storage_limit} bytes"
            )
        self.peak_overhead_bytes = max(self.peak_overhead_bytes, projected)


PhaseCallback = Callable[[str, "MigrationCoordinator"], None]


class MigrationCoordinator:
    """Coordinates one account migration and all traffic to that account."""

    def __init__(
        self,
        routes: RouteTable,
        slot: MigrationSlot | None = None,
        clock: Callable[[], float] = time.monotonic,
    ) -> None:
        self.routes = routes
        self.slot = slot or MigrationSlot()
        self.clock = clock
        self._lock = threading.RLock()
        self._session: _Session | None = None

    def write(
        self,
        account_id: str,
        key: str,
        body: bytes,
    ) -> str:
        """Write an account-scoped key; returns an idempotency operation id."""

        operation_id = uuid.uuid4().hex
        with self._lock:
            session = self._session
            if session and session.account_id == account_id:
                session.write_attempts += 1
            try:
                if session and session.account_id == account_id:
                    return self._write_during_migration(
                        session, operation_id, key, body
                    )
                route = self.routes.resolve(account_id)
                route.store.put(account_id, key, body)
                return operation_id
            except Exception:
                if session and session.account_id == account_id:
                    session.write_failures += 1
                raise

    def _write_during_migration(
        self,
        session: _Session,
        operation_id: str,
        key: str,
        body: bytes,
    ) -> str:
        if session.aborted:
            session.source.put(session.account_id, key, body)
            return operation_id

        if session.phase == Phase.STREAMING:
            try:
                session.reserve(len(body))
            except StorageBudgetExceeded:
                self._recover_to_source(
                    session, PendingWrite(
                        operation_id, session.account_id, key, body, 0, self.clock()
                    )
                )
                return operation_id
            value = session.source.put(session.account_id, key, body)
            session.journal.append(value)
            session.journal_bytes += len(body)
            return operation_id

        if session.phase == Phase.FROZEN:
            try:
                session.reserve(len(body))
            except StorageBudgetExceeded:
                self._recover_to_source(
                    session, PendingWrite(
                        operation_id, session.account_id, key, body, 0, self.clock()
                    )
                )
                return operation_id
            version = self._next_version(session)
            session.write_buffer.append(
                PendingWrite(
                    operation_id,
                    session.account_id,
                    key,
                    body,
                    version,
                    self.clock(),
                )
            )
            return operation_id

        route = self.routes.resolve(session.account_id)
        route.store.put(session.account_id, key, body)
        return operation_id

    def read(self, requester_account_id: str, owner_account_id: str, key: str) -> bytes | None:
        if requester_account_id != owner_account_id:
            raise CrossAccountAccessError(
                f"session for {requester_account_id!r} cannot access "
                f"{owner_account_id!r}"
            )
        with self._lock:
            session = self._session
            if (
                session
                and session.account_id == owner_account_id
                and session.phase == Phase.FROZEN
            ):
                for write in reversed(session.write_buffer.writes):
                    if write.key == key:
                        return write.body
        route = self.routes.resolve(owner_account_id)
        return route.store.get(requester_account_id, owner_account_id, key)

    def run(
        self,
        account_id: str,
        target: AccountStore,
        workload: PhaseCallback | None = None,
        deadline_seconds: float = 20.0,
    ) -> MigrationReport:
        token = self.slot.acquire(account_id)
        started = self.clock()
        session: _Session | None = None
        try:
            route = self.routes.resolve(account_id)
            session = _Session(
                account_id=account_id,
                source=route.store,
                target=target,
                base_revision=route.revision,
                account_data_bytes=max(route.store.account_bytes(account_id), 1),
                storage_limit=max(route.store.account_bytes(account_id), 1) // 4,
                write_buffer=AccountWriteBuffer(
                    max_bytes=max(route.store.account_bytes(account_id), 1) // 4
                ),
            )
            with self._lock:
                self._session = session
            target.replace_account(account_id, route.store.snapshot(account_id))

            if workload:
                workload("streaming", self)
            self._raise_if_aborted(session)
            with self._lock:
                self._apply_journal(session)

            if self.clock() - started > deadline_seconds - 2.0:
                raise DeadlineExceeded(
                    "insufficient time remains before the frozen window"
                )
            with self._lock:
                session.phase = Phase.FROZEN
            if workload:
                workload("frozen", self)
            self._raise_if_aborted(session)
            with self._lock:
                self._apply_frozen_writes(session)
                self._verify(session)

                elapsed = self.clock() - started
                max_delay = max(
                    (self.clock() - write.enqueued_at
                     for write in session.write_buffer.writes),
                    default=0.0,
                )
                if elapsed > deadline_seconds:
                    raise DeadlineExceeded(
                        f"{elapsed:.3f}s exceeds {deadline_seconds:.3f}s deadline"
                    )
                if max_delay > 5.0:
                    raise WriteDelayExceeded(
                        f"write delay {max_delay:.3f}s exceeds 5s"
                    )
                self.routes.flip(account_id, target, session.base_revision)
                session.phase = Phase.COMMITTED
                session.write_buffer.drain()
            elapsed = self.clock() - started
            return MigrationReport(
                account_id=account_id,
                completed=True,
                write_attempts=session.write_attempts,
                write_failures=session.write_failures,
                cross_account_reads=0,
                duration_seconds=elapsed,
                max_write_delay_seconds=max_delay,
                account_data_bytes=session.account_data_bytes,
                extra_storage_bytes=session.peak_overhead_bytes,
                max_concurrent_migrations=1,
            )
        finally:
            with self._lock:
                if session and session.phase != Phase.COMMITTED:
                    session.phase = Phase.ABORTED
                    self._recover_to_source(session)
                self._session = None
            self.slot.release(token)

    def _apply_journal(self, session: _Session) -> None:
        for value in session.journal:
            session.reserve(len(value.body))
            session.target.apply(value)
            session.target_delta_bytes += len(value.body)
        session.journal.clear()
        session.journal_bytes = 0

    def _apply_frozen_writes(self, session: _Session) -> None:
        for write in session.write_buffer.writes:
            session.reserve(len(write.body))
            value = VersionedValue(
                account_id=session.account_id,
                key=write.key,
                body=write.body,
                version=write.version,
            )
            session.target.apply(value)
            session.target_delta_bytes += len(write.body)

    def _next_version(self, session: _Session) -> int:
        versions = [value.version for value in session.journal]
        versions.extend(
            value.version
            for value in session.source.namespace(session.account_id).values()
        )
        versions.extend(
            write.version for write in session.write_buffer.writes
        )
        return max(versions, default=0) + 1

    def _verify(self, session: _Session) -> None:
        target_accounts = session.target.account_ids()
        if session.account_id not in target_accounts:
            raise MigrationError("target lost the account namespace")
        if target_accounts - {session.account_id}:
            raise MigrationError("target contains an unrelated account")
        allowed_keys = set(session.source.namespace(session.account_id))
        allowed_keys.update(write.key for write in session.write_buffer.writes)
        target_keys = set(session.target.namespace(session.account_id))
        if target_keys - allowed_keys:
            raise MigrationError("target contains stale or unknown keys")

        for key, source_value in session.source.namespace(
            session.account_id
        ).items():
            target_value = session.target.namespace(session.account_id).get(key)
            if target_value is None or target_value.body != source_value.body:
                if key not in {write.key for write in session.write_buffer.writes}:
                    raise MigrationError(f"target diverged at key {key!r}")

        for write in session.write_buffer.writes:
            target_value = session.target.namespace(
                session.account_id
            ).get(write.key)
            if target_value is None or target_value.body != write.body:
                raise MigrationError(
                    f"frozen write {write.operation_id} was not applied"
                )

    def _raise_if_aborted(self, session: _Session) -> None:
        if session.aborted:
            raise StorageBudgetExceeded(
                "migration aborted before route flip; source remains primary"
            )

    def _abort(self, session: _Session) -> None:
        session.aborted = True
        session.phase = Phase.ABORTED

    def _recover_to_source(
        self,
        session: _Session,
        final_write: PendingWrite | None = None,
    ) -> None:
        self._abort(session)
        for write in session.write_buffer.writes:
            session.source.put(write.account_id, write.key, write.body)
        if final_write is not None:
            session.source.put(
                final_write.account_id, final_write.key, final_write.body
            )
        session.write_buffer.drain()
