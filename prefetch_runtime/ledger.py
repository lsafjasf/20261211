from __future__ import annotations

import hashlib
import time
from dataclasses import dataclass, field
from threading import Lock


@dataclass(frozen=True)
class MessageIdentity:
    message_id: str
    content_hash: str

    @classmethod
    def from_message(cls, message_id: str, payload: bytes | str = b"") -> "MessageIdentity":
        if isinstance(payload, str):
            payload = payload.encode("utf-8")
        digest = hashlib.sha256(payload).hexdigest()
        return cls(message_id=message_id, content_hash=digest)

    @property
    def key(self) -> str:
        return f"{self.message_id}\x1f{self.content_hash}"


@dataclass
class LedgerEntry:
    key: str
    first_seen_at: float
    completed_at: float | None = None
    outcome: str = "processing"
    delivery_count: int = 1


class IdempotencyLedger:
    """Bounded deduplication ledger for at-least-once redelivery.

    The ledger keeps the first processing outcome for a message identity.
    A redelivery with the same identity is recognized before business logic
    runs, so broker-level duplicate deliveries do not become duplicate side
    effects. Entries expire after ``ttl_seconds`` and are compacted lazily.
    """

    def __init__(self, ttl_seconds: float = 3600.0, max_entries: int = 200_000) -> None:
        if ttl_seconds <= 0 or max_entries <= 0:
            raise ValueError("ttl_seconds and max_entries must be positive")
        self.ttl_seconds = ttl_seconds
        self.max_entries = max_entries
        self._entries: dict[str, LedgerEntry] = {}
        self._lock = Lock()
        self.duplicate_seen = 0
        self.completed = 0

    def begin_delivery(self, identity: MessageIdentity, now: float | None = None) -> tuple[bool, LedgerEntry]:
        """Return ``(is_duplicate, entry)`` and record the delivery attempt."""
        current = time.monotonic() if now is None else now
        key = identity.key
        with self._lock:
            self._expire_locked(current)
            entry = self._entries.get(key)
            if entry is None:
                entry = LedgerEntry(key=key, first_seen_at=current)
                self._entries[key] = entry
                self._trim_locked()
                return False, entry
            entry.delivery_count += 1
            self.duplicate_seen += 1
            return True, entry

    def complete(self, identity: MessageIdentity, outcome: str = "success",
                 now: float | None = None) -> LedgerEntry:
        current = time.monotonic() if now is None else now
        with self._lock:
            entry = self._entries[identity.key]
            entry.completed_at = current
            entry.outcome = outcome
            self.completed += 1
            return entry

    def is_completed(self, identity: MessageIdentity) -> bool:
        with self._lock:
            entry = self._entries.get(identity.key)
            return entry is not None and entry.completed_at is not None

    def size(self) -> int:
        with self._lock:
            return len(self._entries)

    def _expire_locked(self, now: float) -> None:
        # Dict iteration follows insertion order; first-seen timestamps are
        # non-decreasing for newly inserted identities. Remove only the oldest
        # prefix so expiration stays amortized constant per delivery.
        while self._entries:
            oldest_key, oldest = next(iter(self._entries.items()))
            if now - oldest.first_seen_at <= self.ttl_seconds:
                break
            del self._entries[oldest_key]

    def _trim_locked(self) -> None:
        if len(self._entries) <= self.max_entries:
            return
        overflow = len(self._entries) - self.max_entries
        for _ in range(overflow):
            oldest_key, _ = next(iter(self._entries.items()))
            del self._entries[oldest_key]
