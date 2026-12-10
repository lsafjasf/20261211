"""Credential stores used before and after the migration cutover.

Each store maps a login identifier to a :class:`CredentialRecord` holding the
password hash and the canonical identity the login must resolve to. The
identity mapping is verified on every authentication so that a wrong mapping
can never authenticate as another principal.
"""

from __future__ import annotations

import threading
from dataclasses import dataclass


@dataclass(frozen=True)
class CredentialRecord:
    """A single credential entry in either store."""

    user_id: str
    password_hash: str
    identity: str


class CredentialStore:
    """Thread-safe in-memory credential storage.

 The production implementation would back the same interface with the real
    database; the in-memory version keeps the migration logic fully testable.
    """

    def __init__(self, name: str) -> None:
        self.name = name
        self._records: dict[str, CredentialRecord] = {}
        self._lock = threading.RLock()

    def put(self, username: str, record: CredentialRecord) -> None:
        with self._lock:
            self._records[username] = record

    def get(self, username: str) -> CredentialRecord | None:
        with self._lock:
            return self._records.get(username)

    def exists(self, username: str) -> bool:
        with self._lock:
            return username in self._records

    def delete(self, username: str) -> None:
        with self._lock:
            self._records.pop(username, None)

    def count(self) -> int:
        with self._lock:
            return len(self._records)

    def snapshot_usernames(self) -> list[str]:
        with self._lock:
            return list(self._records)
