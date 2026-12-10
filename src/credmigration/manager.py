"""Dual-storage credential migration manager.

Migration states:

* ``LEGACY``      - the old credential store serves all traffic.
* ``DUAL_WRITE``  - writes land in both stores while the new store is backfilled.
* ``DUAL_READ``   - cutover done; the new store is primary and the old store
                    remains a verified fallback for a bounded grace window.
* ``NEW_ONLY``    - grace window elapsed; only the new store is consulted.

Every authentication in ``DUAL_READ`` cross-checks the identity mapping
between the two stores so a wrong mapping can never authenticate.
"""

from __future__ import annotations

import enum
import threading
import time
from dataclasses import dataclass

from .hashes import hash_legacy, hash_password, needs_upgrade, verify_password
from .metrics import Metrics
from .stores import CredentialRecord, CredentialStore


class MigrationState(enum.Enum):
    LEGACY = "legacy"
    DUAL_WRITE = "dual_write"
    DUAL_READ = "dual_read"
    NEW_ONLY = "new_only"


class MigrationError(RuntimeError):
    """Raised when a cutover is attempted before the stores are in sync."""


@dataclass(frozen=True)
class AuthResult:
    success: bool
    reason: str
    identity: str | None = None
    fallback_used: bool = False


@dataclass(frozen=True)
class BackfillReport:
    missing_in_new: list[str]
    identity_mismatches: list[str]

    @property
    def ready(self) -> bool:
        return not self.missing_in_new and not self.identity_mismatches


class CredentialMigrationManager:
    def __init__(
        self,
        legacy_store: CredentialStore,
        new_store: CredentialStore,
        *,
        grace_seconds: float = 7_200.0,
        pbkdf2_iterations: int = 100_000,
        clock=time.monotonic,
        metrics: Metrics | None = None,
    ) -> None:
        self.legacy = legacy_store
        self.new = new_store
        self.grace_seconds = grace_seconds
        self.pbkdf2_iterations = pbkdf2_iterations
        self._clock = clock
        self.metrics = metrics or Metrics()
        self._state = MigrationState.LEGACY
        self._cutover_at: float | None = None
        self._lock = threading.RLock()

    @property
    def state(self) -> MigrationState:
        return self._state

    def grace_remaining(self) -> float:
        if self._cutover_at is None:
            return self.grace_seconds
        elapsed = self._clock() - self._cutover_at
        return max(0.0, self.grace_seconds - elapsed)

    def _within_grace(self) -> bool:
        return self.grace_remaining() > 0.0

    def put_credential(
        self, username: str, password: str, identity: str, *, legacy_hash: str | None = None
    ) -> None:
        """Create or update a credential in the stores appropriate for the state."""
        record_new = CredentialRecord(identity, hash_password(
            password, iterations=self.pbkdf2_iterations), identity)
        record_old = CredentialRecord(
            identity, legacy_hash or hash_legacy(password), identity
        )
        with self._lock:
            if self._state == MigrationState.NEW_ONLY:
                self.new.put(username, record_new)
            elif self._state == MigrationState.LEGACY:
                self.legacy.put(username, record_old)
            else:
                self.legacy.put(username, record_old)
                self.new.put(username, record_new)

    def authenticate(
        self, username: str, password: str, *, expected_identity: str | None = None
    ) -> AuthResult:
        started = self._clock()
        if self._state == MigrationState.LEGACY or self._state == MigrationState.DUAL_WRITE:
            result = self._authenticate_legacy(username, password, expected_identity)
        elif self._state == MigrationState.NEW_ONLY:
            result = self._authenticate_new_only(username, password, expected_identity)
        else:
            result = self._authenticate_dual_read(username, password, expected_identity)
        latency_ms = (self._clock() - started) * 1000.0
        if result.success:
            self.metrics.record_success(latency_ms)
        else:
            self.metrics.record_failure(latency_ms)
        return result

    def _identity_ok(
        self, record: CredentialRecord, expected_identity: str | None
    ) -> bool:
        if expected_identity is not None and record.identity != expected_identity:
            self.metrics.record_identity_mismatch()
            return False
        return True

    def _authenticate_legacy(
        self, username: str, password: str, expected_identity: str | None
    ) -> AuthResult:
        record = self.legacy.get(username)
        if record is None:
            return AuthResult(False, "unknown_user")
        if not self._identity_ok(record, expected_identity):
            return AuthResult(False, "identity_mismatch", record.identity)
        if not verify_password(password, record.password_hash):
            return AuthResult(False, "bad_password")
        return AuthResult(True, "ok", record.identity)

    def _authenticate_new_only(
        self, username: str, password: str, expected_identity: str | None
    ) -> AuthResult:
        record = self.new.get(username)
        if record is None:
            return AuthResult(False, "unknown_user")
        if not self._identity_ok(record, expected_identity):
            return AuthResult(False, "identity_mismatch", record.identity)
        if not verify_password(password, record.password_hash):
            return AuthResult(False, "bad_password")
        return AuthResult(True, "ok", record.identity)

    def _upgrade_legacy_record(
        self, username: str, password: str, legacy_record: CredentialRecord
    ) -> CredentialRecord:
        upgraded = CredentialRecord(
            legacy_record.user_id,
            hash_password(password, iterations=self.pbkdf2_iterations),
            legacy_record.identity,
        )
        self.new.put(username, upgraded)
        self.metrics.record_upgrade()
        return upgraded

    def _authenticate_dual_read(
        self, username: str, password: str, expected_identity: str | None
    ) -> AuthResult:
        record = self.new.get(username)
        legacy_record = self.legacy.get(username)
        if record is not None and legacy_record is not None:
            if record.identity != legacy_record.identity:
                self.metrics.record_identity_mismatch()
                return AuthResult(False, "identity_mismatch", record.identity)
        if record is not None:
            if not self._identity_ok(record, expected_identity):
                return AuthResult(False, "identity_mismatch", record.identity)
            if verify_password(password, record.password_hash):
                if needs_upgrade(record.password_hash):
                    record = self._upgrade_legacy_record(username, password, record)
                return AuthResult(True, "ok", record.identity)
        if not self._within_grace():
            if record is None:
                return AuthResult(False, "unknown_user")
            return AuthResult(False, "bad_password")
        if legacy_record is None:
            return AuthResult(False, "unknown_user" if record is None else "bad_password")
        if not self._identity_ok(legacy_record, expected_identity):
            return AuthResult(False, "identity_mismatch", legacy_record.identity)
        if not verify_password(password, legacy_record.password_hash):
            return AuthResult(False, "bad_password")
        self.metrics.record_legacy_fallback()
        if record is None:
            self._upgrade_legacy_record(username, password, legacy_record)
        return AuthResult(True, "legacy_fallback", legacy_record.identity, True)

    # ------------------------------------------------------------------
    # State transitions and backfill
    # ------------------------------------------------------------------

    def enable_dual_write(self) -> None:
        with self._lock:
            if self._state != MigrationState.LEGACY:
                raise MigrationError(f"dual_write only allowed from legacy, got {self._state}")
            self._state = MigrationState.DUAL_WRITE

    def backfill_report(self) -> BackfillReport:
        """Compare the two stores and report every drift that blocks cutover."""
        missing: list[str] = []
        mismatches: list[str] = []
        for username in self.legacy.snapshot_usernames():
            old = self.legacy.get(username)
            new = self.new.get(username)
            if new is None:
                missing.append(username)
            elif new.identity != old.identity:
                mismatches.append(username)
        return BackfillReport(missing, mismatches)

    def backfill_from_legacy(self) -> BackfillReport:
        """Copy legacy entries missing from the new store without rehashing.

        The legacy hash is preserved and lazily upgraded on first successful
        login, which keeps the bulk cutover cheap and avoids touching
        credentials that may never authenticate again.
        """
        report = self.backfill_report()
        for username in report.missing_in_new:
            old = self.legacy.get(username)
            self.new.put(username, CredentialRecord(
                old.user_id, old.password_hash, old.identity
            ))
        return self.backfill_report()

    def cutover(self) -> BackfillReport:
        """Atomically switch the new store to primary within the lock.

        The readiness check runs first; the state assignment itself is O(1),
        so the effective switch is far below the 15s budget.
        """
        with self._lock:
            if self._state not in (
                MigrationState.DUAL_WRITE, MigrationState.LEGACY
            ):
                raise MigrationError(f"cutover not allowed from {self._state}")
            report = self.backfill_report()
            if not report.ready:
                raise MigrationError(
                    f"stores out of sync: missing={report.missing_in_new} "
                    f"mismatches={report.identity_mismatches}"
                )
            self._state = MigrationState.DUAL_READ
            self._cutover_at = self._clock()
            return report

    def expire_grace(self) -> None:
        """End the fallback window; called by the 2h expiry job."""
        with self._lock:
            if self._state != MigrationState.DUAL_READ:
                raise MigrationError("grace expiry only applies after cutover")
            self._state = MigrationState.NEW_ONLY

    def maybe_expire_grace(self) -> bool:
        """Expire the fallback window automatically once the grace elapses."""
        with self._lock:
            if self._state == MigrationState.DUAL_READ and not self._within_grace():
                self._state = MigrationState.NEW_ONLY
                return True
            return False
