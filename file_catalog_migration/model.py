"""In-memory representations of catalog rows and change events."""

from __future__ import annotations

import json
from dataclasses import asdict, dataclass

from . import paths


@dataclass(frozen=True)
class FileMetadata:
    """One version of a file's metadata.

    ``canonical_path`` is the identity used by reads; ``file_id`` stays
    stable across renames so history can be joined.
    """

    file_id: int
    canonical_path: str
    parent_path: str
    name: str
    size_bytes: int
    inode: int | None
    checksum_sha256: str
    version: int
    updated_at_ns: int
    deleted: bool = False
    op_id: str = ""

    @staticmethod
    def from_values(
        *,
        file_id: int,
        path: str,
        size_bytes: int,
        inode: int | None,
        checksum_sha256: str,
        version: int,
        updated_at_ns: int,
        deleted: bool = False,
        op_id: str = "",
    ) -> "FileMetadata":
        canonical = paths.canonicalize(path)
        parent, name = paths.split_path(canonical)
        return FileMetadata(
            file_id=int(file_id),
            canonical_path=canonical,
            parent_path=parent,
            name=name,
            size_bytes=int(size_bytes),
            inode=None if inode is None else int(inode),
            checksum_sha256=checksum_sha256 or "",
            version=int(version),
            updated_at_ns=int(updated_at_ns),
            deleted=bool(deleted),
            op_id=op_id or "",
        )

    def validate(self) -> None:
        if self.size_bytes < 0:
            raise ValueError("size_bytes must be non-negative")
        if self.version <= 0:
            raise ValueError("version must be positive")
        if self.updated_at_ns < 0:
            raise ValueError("updated_at_ns must be non-negative")
        paths.validate_projection(
            self.canonical_path, self.parent_path, self.name
        )

    def as_row(self) -> tuple[object, ...]:
        return (
            self.file_id,
            self.canonical_path,
            self.parent_path,
            self.name,
            self.size_bytes,
            self.inode,
            self.checksum_sha256,
            self.version,
            self.updated_at_ns,
            1 if self.deleted else 0,
            self.op_id,
        )

    @staticmethod
    def from_row(row: tuple[object, ...]) -> "FileMetadata":
        return FileMetadata(
            file_id=row[0],
            canonical_path=row[1],
            parent_path=row[2],
            name=row[3],
            size_bytes=row[4],
            inode=row[5],
            checksum_sha256=row[6],
            version=row[7],
            updated_at_ns=row[8],
            deleted=bool(row[9]),
            op_id=row[10] or "",
        )


@dataclass(frozen=True)
class ChangeEvent:
    """A journaled metadata mutation, the unit of dual-write replay."""

    op_id: str
    op_type: str  # "upsert" | "delete"
    file_id: int
    payload: dict[str, object]
    created_at_ns: int
    source_seq: int | None = None

    def payload_json(self) -> str:
        return json.dumps(self.payload, sort_keys=True, separators=(",", ":"))

    @staticmethod
    def from_upsert(meta: FileMetadata, op_id: str, now_ns: int) -> "ChangeEvent":
        payload = asdict(meta)
        payload["path"] = meta.canonical_path
        payload["op_id"] = op_id
        return ChangeEvent(
            op_id=op_id,
            op_type="upsert",
            file_id=meta.file_id,
            payload=payload,
            created_at_ns=now_ns,
        )

    @staticmethod
    def from_delete(meta: FileMetadata, op_id: str, now_ns: int) -> "ChangeEvent":
        payload = asdict(meta)
        payload["path"] = meta.canonical_path
        payload["deleted"] = True
        payload["op_id"] = op_id
        return ChangeEvent(
            op_id=op_id,
            op_type="delete",
            file_id=meta.file_id,
            payload=payload,
            created_at_ns=now_ns,
        )

    def to_metadata(self) -> FileMetadata:
        data = dict(self.payload)
        data.pop("path", None)
        return FileMetadata(**data)

    @staticmethod
    def from_journal_row(row: tuple[object, ...]) -> "ChangeEvent":
        return ChangeEvent(
            op_id=row[2],
            op_type=row[3],
            file_id=row[4],
            payload=json.loads(row[5]),
            created_at_ns=row[6],
            source_seq=row[1],
        )
