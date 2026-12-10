"""Dual-write and per-object read-switch control plane."""

from __future__ import annotations

import threading
import time
import uuid
from dataclasses import dataclass, field
from typing import Callable

from .bandwidth import BandwidthGovernor
from .endpoint import ObjectEndpoint
from .models import (
    ConcurrentVersionChange,
    EndpointUnavailable,
    ManifestEntry,
    MigrationReport,
    ObjectNotFound,
    ReadEndpoint,
    ReadResult,
    StoredObject,
    VersionMismatch,
    checksum,
)


@dataclass
class CoordinatorStats:
    tracked_objects: int = 0
    migrated_objects: int = 0
    acknowledged_writes: int = 0
    bytes_copied: int = 0
    wrong_version_reads: int = 0
    version_verification_failures: int = 0
    safe_fallbacks: int = 0
    switch_latencies_ms: list[float] = field(default_factory=list)


class ObjectMigrationCoordinator:
    """Coordinates source/target replicas behind one per-object manifest.

    New writes are acknowledged only after both endpoints store the same
    logical revision and the manifest commit succeeds. Reads always pin an
    exact revision and verify its checksum. These two rules are what make the
    loss and wrong-version budgets zero rather than best-effort.
    """

    COPY_CHUNK_BYTES = 8 * 1024 * 1024

    def __init__(
        self,
        source: ObjectEndpoint,
        target: ObjectEndpoint,
        *,
        migration_id: str | None = None,
        governor: BandwidthGovernor | None = None,
        clock: Callable[[], float] = time.monotonic,
    ) -> None:
        if source.name == target.name:
            raise ValueError("source and target endpoints need distinct names")
        self.source = source
        self.target = target
        self.migration_id = migration_id or uuid.uuid4().hex
        self.governor = governor
        self._clock = clock
        self._state_lock = threading.Lock()
        self._stats_lock = threading.Lock()
        self._locks_guard = threading.Lock()
        self._locks: dict[str, threading.RLock] = {}
        self._entries: dict[str, ManifestEntry] = {}
        self._stats = CoordinatorStats()

    def _next_version(self) -> str:
        return f"{self.migration_id}:{uuid.uuid4().hex}"

    def _key_lock(self, key: str) -> threading.RLock:
        with self._locks_guard:
            return self._locks.setdefault(key, threading.RLock())

    def _get_entry(self, key: str) -> ManifestEntry | None:
        with self._state_lock:
            return self._entries.get(key)

    def _store_entry(self, entry: ManifestEntry) -> None:
        with self._state_lock:
            self._entries[entry.key] = entry
            tracked = len(self._entries)
        with self._stats_lock:
            self._stats.tracked_objects = tracked

    def track(self, key: str) -> ManifestEntry:
        """Start managing an existing source object without switching its reads."""
        with self._key_lock(key):
            existing = self._get_entry(key)
            if existing is not None:
                return existing
            source_obj = self.source.current(key)
            target_obj = None
            try:
                candidate = self.target.get_logical(key, source_obj.logical_version)
                if candidate.same_revision(source_obj):
                    target_obj = candidate
            except (ObjectNotFound, EndpointUnavailable):
                pass
            entry = ManifestEntry(
                key=key,
                source=source_obj,
                target=target_obj,
                read_endpoint=ReadEndpoint.SOURCE,
            )
            self._store_entry(entry)
            return entry

    def manifest(self, key: str) -> ManifestEntry:
        with self._key_lock(key):
            entry = self._get_entry(key)
            if entry is None:
                raise ObjectNotFound(f"{key}: object is not tracked")
            return entry

    def stats(self) -> CoordinatorStats:
        with self._stats_lock:
            return CoordinatorStats(
                tracked_objects=self._stats.tracked_objects,
                migrated_objects=self._stats.migrated_objects,
                acknowledged_writes=self._stats.acknowledged_writes,
                bytes_copied=self._stats.bytes_copied,
                wrong_version_reads=self._stats.wrong_version_reads,
                version_verification_failures=(
                    self._stats.version_verification_failures
                ),
                safe_fallbacks=self._stats.safe_fallbacks,
                switch_latencies_ms=list(self._stats.switch_latencies_ms),
            )

    def write(
        self,
        key: str,
        data: bytes,
        *,
        logical_version: str | None = None,
    ) -> str:
        """Dual-write a revision and return only after the manifest commits."""
        version = logical_version or self._next_version()
        with self._key_lock(key):
            entry = self._get_entry(key)
            source_obj = self.source.put(key, data, logical_version=version)
            target_obj = self.target.put(key, data, logical_version=version)
            if not source_obj.same_revision(target_obj):
                raise VersionMismatch(f"{key}: dual write produced different revisions")
            if entry is None:
                entry = ManifestEntry(
                    key=key,
                    source=source_obj,
                    target=target_obj,
                    read_endpoint=ReadEndpoint.TARGET,
                )
            else:
                entry = entry.with_replicas(
                    source=source_obj,
                    target=target_obj,
                    read_endpoint=ReadEndpoint.TARGET,
                )
            self._store_entry(entry)
            with self._stats_lock:
                self._stats.acknowledged_writes += 1
            return version

    def read(self, key: str) -> ReadResult:
        """Read the pinned revision, verifying checksum before returning bytes."""
        with self._key_lock(key):
            entry = self.manifest(key)
            selected = entry.read_endpoint
            endpoint = self.target if selected is ReadEndpoint.TARGET else self.source
            pinned = entry.current()
            try:
                served = endpoint.get_version(key, pinned.version_id)
            except (ObjectNotFound, EndpointUnavailable):
                if selected is not ReadEndpoint.TARGET:
                    raise
                fallback = self.source.get_version(key, entry.source.version_id)
                self._verify(entry.key, pinned, fallback)
                with self._stats_lock:
                    self._stats.safe_fallbacks += 1
                return self._result(fallback, fallback=True)
            self._verify(key, pinned, served)
            return self._result(served, fallback=False)

    def _verify(
        self, key: str, pinned: StoredObject, candidate: StoredObject
    ) -> None:
        if (
            not candidate.same_revision(pinned)
            or checksum(candidate.data) != pinned.content_checksum
        ):
            with self._stats_lock:
                self._stats.version_verification_failures += 1
            raise VersionMismatch(
                f"{key}: expected {pinned.logical_version} "
                f"({pinned.content_checksum}), got "
                f"{candidate.logical_version} ({candidate.content_checksum})"
            )

    @staticmethod
    def _result(obj: StoredObject, *, fallback: bool) -> ReadResult:
        return ReadResult(
            key=obj.key,
            logical_version=obj.logical_version,
            content_checksum=obj.content_checksum,
            size=obj.size,
            data=obj.data,
            served_by=obj.endpoint,
            fallback=fallback,
        )

    def migrate(self, key: str) -> MigrationReport:
        """Copy one pinned source revision, verify it, then switch that object."""
        with self._key_lock(key):
            entry = self._get_entry(key) or self.track(key)
            snapshot = entry.source
            current = self.source.current(key)
            if not current.same_revision(snapshot):
                raise ConcurrentVersionChange(
                    f"{key}: source moved from {snapshot.logical_version} "
                    f"to {current.logical_version}"
                )

            source_obj = self.source.get_version(key, snapshot.version_id)
            copy_started = self._clock()
            copied = 0
            data = source_obj.data
            for offset in range(0, len(data), self.COPY_CHUNK_BYTES):
                chunk_size = min(self.COPY_CHUNK_BYTES, len(data) - offset)
                if self.governor is not None:
                    self.governor.consume(chunk_size)
                copied += chunk_size
            try:
                target_obj = self.target.get_logical(key, snapshot.logical_version)
            except ObjectNotFound:
                try:
                    target_current = self.target.current(key)
                except ObjectNotFound:
                    target_obj = self.target.put(
                        key, data, logical_version=snapshot.logical_version
                    )
                else:
                    if not target_current.same_revision(snapshot):
                        raise ConcurrentVersionChange(
                            f"{key}: refusing to overwrite target revision "
                            f"{target_current.logical_version} with "
                            f"{snapshot.logical_version}"
                        )
                    target_obj = target_current
            if not target_obj.same_revision(snapshot):
                raise VersionMismatch(f"{key}: copied revision does not match source")
            copy_ms = (self._clock() - copy_started) * 1000.0

            current = self.source.current(key)
            if not current.same_revision(snapshot):
                raise ConcurrentVersionChange(
                    f"{key}: source changed while copying {snapshot.logical_version}"
                )

            switch_started = self._clock()
            switched_at = self._clock()
            self._store_entry(entry.with_replicas(
                source=snapshot,
                target=target_obj,
                read_endpoint=ReadEndpoint.TARGET,
                switched_at=switched_at,
            ))
            switch_ms = (self._clock() - switch_started) * 1000.0
            with self._stats_lock:
                self._stats.migrated_objects += 1
                self._stats.bytes_copied += copied
                self._stats.switch_latencies_ms.append(switch_ms)
            return MigrationReport(
                key=key,
                logical_version=snapshot.logical_version,
                source_version_id=snapshot.version_id,
                target_version_id=target_obj.version_id,
                bytes_copied=copied,
                copy_ms=copy_ms,
                switch_latency_ms=switch_ms,
            )

    def rollback(self, key: str) -> None:
        """Route reads back to the source without deleting any revision."""
        with self._key_lock(key):
            entry = self.manifest(key)
            restored = self.source.get_version(key, entry.source.version_id)
            self._verify(key, entry.source, restored)
            self._store_entry(entry.with_replicas(
                source=restored,
                target=entry.target,
                read_endpoint=ReadEndpoint.SOURCE,
                switched_at=self._clock(),
            ))
