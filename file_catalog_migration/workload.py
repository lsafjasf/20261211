"""Deterministic workload generation for seeding and migration traffic."""

from __future__ import annotations

import hashlib
import itertools
from dataclasses import dataclass

from .model import ChangeEvent, FileMetadata
from .store import now_ns

_COUNTER = itertools.count()


def _checksum(file_id: int, *parts: object) -> str:
    digest = hashlib.sha256()
    digest.update(str(file_id).encode())
    for part in parts:
        digest.update(b"|")
        digest.update(str(part).encode())
    return digest.hexdigest()


def seed_row(file_id: int, *, base_ns: int) -> FileMetadata:
    tenant = (file_id % 128) + 1
    project = (file_id // 1000) % 256
    shard = file_id % 64
    path = (
        f"/data/tenants/t{tenant:04d}/projects/p{project:04d}/"
        f"shards/s{shard:02d}/files/file-{file_id:010d}.dat"
    )
    return FileMetadata.from_values(
        file_id=file_id,
        path=path,
        size_bytes=1024 + (file_id * 7919) % (2 * 1024 * 1024),
        inode=1_000_000 + file_id,
        checksum_sha256=_checksum(file_id, path, "v1"),
        version=1,
        updated_at_ns=base_ns + file_id * 1000,
    )


def seed_rows(count: int, *, base_ns: int | None = None, batch_size: int = 20000):
    base_ns = 1_796_900_000_000_000_000 if base_ns is None else base_ns
    batch: list[FileMetadata] = []
    for file_id in range(1, count + 1):
        batch.append(seed_row(file_id, base_ns=base_ns))
        if len(batch) >= batch_size:
            yield batch
            batch = []
    if batch:
        yield batch


@dataclass
class TrafficPlan:
    inserted: int = 0
    updated: int = 0
    renamed: int = 0
    deleted: int = 0

    @property
    def operations(self) -> int:
        return self.inserted + self.updated + self.renamed + self.deleted


def migration_traffic(
    *,
    existing_ids: list[int],
    id_start: int,
    now: int | None = None,
) -> tuple[list[ChangeEvent], TrafficPlan]:
    """Fixed-shape mixed traffic: 40 inserts / 60 updates / 30 renames / 20 deletes."""
    now = now_ns() if now is None else now
    events: list[ChangeEvent] = []
    plan = TrafficPlan()
    next_id = itertools.count(id_start)

    def make_meta(file_id: int, path: str, *, version: int, deleted: bool) -> FileMetadata:
        return FileMetadata.from_values(
            file_id=file_id,
            path=path,
            size_bytes=4096 + (file_id * 104729) % (4 * 1024 * 1024),
            inode=1_000_000 + file_id,
            checksum_sha256=_checksum(file_id, path, version),
            version=version,
            updated_at_ns=now + file_id,
            deleted=deleted,
        )

    for index in range(40):
        file_id = next(next_id)
        path = f"/data/ingest/batch-{index // 10:03d}/file-{file_id:010d}.dat"
        op_id = f"migration-insert-{file_id}-2"
        meta = make_meta(file_id, path, version=1, deleted=False)
        events.append(ChangeEvent.from_upsert(meta, op_id, now + index))
        plan.inserted += 1

    for index, file_id in enumerate(existing_ids[:60]):
        current = seed_row(file_id, base_ns=1_796_900_000_000_000_000)
        meta = FileMetadata.from_values(
            file_id=file_id,
            path=current.canonical_path,
            size_bytes=current.size_bytes + 4096,
            inode=current.inode,
            checksum_sha256=_checksum(file_id, current.canonical_path, "v2"),
            version=2,
            updated_at_ns=now + 100 + index,
        )
        op_id = f"migration-update-{file_id}-2"
        events.append(ChangeEvent.from_upsert(meta, op_id, now + 100 + index))
        plan.updated += 1

    for index, file_id in enumerate(existing_ids[60:90]):
        path = f"/data/renamed/batch-{index // 10:03d}/file-{file_id:010d}.dat"
        meta = make_meta(file_id, path, version=2, deleted=False)
        op_id = f"migration-rename-{file_id}-2"
        events.append(ChangeEvent.from_upsert(meta, op_id, now + 200 + index))
        plan.renamed += 1

    for index, file_id in enumerate(existing_ids[90:110]):
        current = seed_row(file_id, base_ns=1_796_900_000_000_000_000)
        meta = FileMetadata.from_values(
            file_id=file_id,
            path=current.canonical_path,
            size_bytes=current.size_bytes,
            inode=current.inode,
            checksum_sha256=current.checksum_sha256,
            version=3,
            updated_at_ns=now + 300 + index,
            deleted=True,
        )
        op_id = f"migration-delete-{file_id}-2"
        events.append(ChangeEvent.from_delete(meta, op_id, now + 300 + index))
        plan.deleted += 1

    return events, plan


def cost_event_factory(id_start: int):
    """Builds unique deterministic events for the write-cost benchmark."""
    ids = itertools.count(id_start)

    def factory(round_index: int, op_index: int) -> ChangeEvent:
        file_id = next(ids)
        path = (
            f"/data/dual/r{round_index:02d}/"
            f"file-{file_id:010d}.dat"
        )
        meta = FileMetadata.from_values(
            file_id=file_id,
            path=path,
            size_bytes=8192 + (file_id % 262144),
            inode=22_000_000 + file_id,
            checksum_sha256=_checksum(file_id, path, round_index, op_index),
            version=1,
            updated_at_ns=now_ns(),
        )
        op_id = f"dual-r{round_index}-op-{file_id}"
        return ChangeEvent.from_upsert(meta, op_id, now_ns())

    return factory
