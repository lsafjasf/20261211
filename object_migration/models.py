"""Core data types for the object-storage endpoint migration."""

from __future__ import annotations

import hashlib
from dataclasses import dataclass, replace
from enum import Enum


class MigrationError(RuntimeError):
    """Base error raised by the migration control plane."""


class ObjectNotFound(MigrationError):
    """The requested object does not exist or has not been committed."""


class VersionMismatch(MigrationError):
    """The stored object does not match the version pinned by the manifest."""


class IdempotencyConflict(MigrationError):
    """A retry reused a logical version token with different content."""


class EndpointUnavailable(MigrationError):
    """An endpoint rejected an operation and cannot be used for acknowledgements."""


class ConcurrentVersionChange(MigrationError):
    """The source changed while its snapshot was being copied."""


class ReadEndpoint(str, Enum):
    SOURCE = "source"
    TARGET = "target"


def checksum(data: bytes) -> str:
    """Return the content digest used for copy and read verification."""
    return hashlib.sha256(data).hexdigest()


@dataclass(frozen=True, slots=True)
class StoredObject:
    """An immutable object revision stored at one endpoint."""

    endpoint: str
    key: str
    version_id: str
    logical_version: str
    content_checksum: str
    size: int
    data: bytes

    def same_revision(self, other: StoredObject) -> bool:
        return (
            self.key == other.key
            and self.logical_version == other.logical_version
            and self.content_checksum == other.content_checksum
            and self.size == other.size
        )


@dataclass(frozen=True, slots=True)
class ManifestEntry:
    """Commit record that pins the revisions visible to readers."""

    key: str
    source: StoredObject
    target: StoredObject | None
    read_endpoint: ReadEndpoint
    generation: int = 1
    switched_at: float | None = None

    def replica(self, endpoint: ReadEndpoint) -> StoredObject:
        if endpoint is ReadEndpoint.TARGET:
            if self.target is None:
                raise ObjectNotFound(f"{self.key}: target replica is not ready")
            return self.target
        return self.source

    def current(self) -> StoredObject:
        return self.replica(self.read_endpoint)

    def with_replicas(
        self,
        *,
        source: StoredObject,
        target: StoredObject | None,
        read_endpoint: ReadEndpoint | None = None,
        switched_at: float | None = None,
    ) -> ManifestEntry:
        return replace(
            self,
            source=source,
            target=target,
            read_endpoint=read_endpoint or self.read_endpoint,
            generation=self.generation + 1,
            switched_at=switched_at if switched_at is not None else self.switched_at,
        )


@dataclass(frozen=True, slots=True)
class ReadResult:
    key: str
    logical_version: str
    content_checksum: str
    size: int
    data: bytes
    served_by: str
    fallback: bool = False


@dataclass(frozen=True, slots=True)
class MigrationReport:
    key: str
    logical_version: str
    source_version_id: str
    target_version_id: str
    bytes_copied: int
    copy_ms: float
    switch_latency_ms: float
