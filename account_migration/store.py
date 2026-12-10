"""A strict, account-namespaced in-memory store for the reference flow."""

from __future__ import annotations

import hashlib
from dataclasses import dataclass


class CrossAccountAccessError(PermissionError):
    """Raised when a scoped session touches another account's namespace."""


@dataclass(frozen=True)
class VersionedValue:
    account_id: str
    key: str
    body: bytes
    version: int


class AccountStore:
    """Models the namespace and connection-scope boundary of a real database.

    Every record is physically namespaced by ``account_id`` and a scoped
    session can only name its own owner. This makes cross-account reads fail
    closed rather than relying on query review.
    """

    def __init__(self, name: str) -> None:
        self.name = name
        self._accounts: dict[str, dict[str, VersionedValue]] = {}
        self._next_version = 1

    def namespace(self, account_id: str) -> dict[str, VersionedValue]:
        return self._accounts.setdefault(account_id, {})

    def put(self, account_id: str, key: str, body: bytes) -> VersionedValue:
        if not account_id:
            raise ValueError("account_id is required")
        version = self._next_version
        self._next_version += 1
        value = VersionedValue(account_id, key, body, version)
        self.namespace(account_id)[key] = value
        return value

    def get(self, reader_account_id: str, owner_account_id: str, key: str) -> bytes | None:
        self.assert_same_account(reader_account_id, owner_account_id)
        value = self.namespace(owner_account_id).get(key)
        return value.body if value else None

    def assert_same_account(self, reader: str, owner: str) -> None:
        if reader != owner:
            raise CrossAccountAccessError(
                f"session for {reader!r} cannot access {owner!r}"
            )

    def snapshot(self, account_id: str) -> dict[str, VersionedValue]:
        return dict(self.namespace(account_id))

    def replace_account(
        self,
        account_id: str,
        values: dict[str, VersionedValue],
    ) -> None:
        copied = {}
        for key, value in values.items():
            if value.account_id != account_id:
                raise CrossAccountAccessError(
                    f"snapshot row for {value.account_id!r} "
                    f"cannot enter {account_id!r}"
                )
            copied[key] = VersionedValue(
                account_id, key, value.body, value.version
            )
        self._accounts[account_id] = copied

    def apply(self, value: VersionedValue) -> None:
        current = self.namespace(value.account_id).get(value.key)
        if current is None or current.version < value.version:
            self.namespace(value.account_id)[value.key] = value

    def account_bytes(self, account_id: str) -> int:
        return sum(len(value.body) for value in self.namespace(account_id).values())

    def checksum(self, account_id: str) -> str:
        digest = hashlib.sha256()
        for key, value in sorted(self.namespace(account_id).items()):
            digest.update(key.encode())
            digest.update(b"\0")
            digest.update(value.body)
            digest.update(b"\0")
        return digest.hexdigest()

    def account_ids(self) -> set[str]:
        return {account for account, rows in self._accounts.items() if rows}
