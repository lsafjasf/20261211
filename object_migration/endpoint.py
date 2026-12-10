"""Endpoint abstraction and an in-memory implementation for local verification."""

from __future__ import annotations

from collections import defaultdict
from dataclasses import dataclass, field
from typing import Protocol

from .models import (
    EndpointUnavailable,
    IdempotencyConflict,
    ObjectNotFound,
    StoredObject,
    checksum,
)


class ObjectEndpoint(Protocol):
    name: str

    def put(
        self, key: str, data: bytes, *, logical_version: str
    ) -> StoredObject: ...

    def get_version(self, key: str, version_id: str) -> StoredObject: ...

    def get_logical(
        self, key: str, logical_version: str
    ) -> StoredObject: ...

    def current(self, key: str) -> StoredObject: ...


@dataclass
class InMemoryEndpoint:
    """Versioned, idempotent endpoint used by the reference coordinator.

    The endpoint keeps every revision, so it can emulate a bucket with
    versioning enabled. A production adapter must enable bucket versioning
    (or use immutable object keys) to provide the same guarantee.
    """

    name: str
    available: bool = True
    _next_version_id: int = 0
    _current: dict[str, str] = field(default_factory=dict)
    _by_logical: dict[tuple[str, str], StoredObject] = field(default_factory=dict)
    _by_version: dict[tuple[str, str], StoredObject] = field(default_factory=dict)
    _put_counts: dict[str, int] = field(default_factory=lambda: defaultdict(int))

    def _require_available(self) -> None:
        if not self.available:
            raise EndpointUnavailable(f"{self.name}: endpoint unavailable")

    def put(
        self, key: str, data: bytes, *, logical_version: str
    ) -> StoredObject:
        self._require_available()
        digest = checksum(data)
        existing = self._by_logical.get((key, logical_version))
        if existing is not None:
            if existing.content_checksum != digest or existing.size != len(data):
                raise IdempotencyConflict(
                    f"{self.name}/{key}: {logical_version} reused with new content"
                )
            return existing

        self._next_version_id += 1
        version_id = f"{self.name}-v{self._next_version_id}"
        stored = StoredObject(
            endpoint=self.name,
            key=key,
            version_id=version_id,
            logical_version=logical_version,
            content_checksum=digest,
            size=len(data),
            data=data,
        )
        self._by_logical[(key, logical_version)] = stored
        self._by_version[(key, version_id)] = stored
        self._current[key] = logical_version
        self._put_counts[key] += 1
        return stored

    def _lookup(self, key: str, stored: StoredObject | None) -> StoredObject:
        if stored is None:
            raise ObjectNotFound(f"{self.name}/{key}: object not found")
        if checksum(stored.data) != stored.content_checksum:
            raise ObjectNotFound(f"{self.name}/{key}: stored content is corrupt")
        return stored

    def get_version(self, key: str, version_id: str) -> StoredObject:
        self._require_available()
        return self._lookup(key, self._by_version.get((key, version_id)))

    def get_logical(self, key: str, logical_version: str) -> StoredObject:
        self._require_available()
        return self._lookup(key, self._by_logical.get((key, logical_version)))

    def current(self, key: str) -> StoredObject:
        self._require_available()
        logical_version = self._current.get(key)
        if logical_version is None:
            raise ObjectNotFound(f"{self.name}/{key}: object not found")
        return self.get_logical(key, logical_version)

    def put_count(self, key: str) -> int:
        return self._put_counts[key]
