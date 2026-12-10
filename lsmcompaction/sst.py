"""SSTable storage and atomic staging-file publication."""

from __future__ import annotations

import json
import os
import uuid
from dataclasses import dataclass
from pathlib import Path
from typing import Any, Iterable, Iterator

from .records import Record


class DiskGrowthExceeded(RuntimeError):
    """Compaction output exceeded its declared disk-growth allowance."""


@dataclass(frozen=True, slots=True)
class SSTable:
    table_id: str
    path: Path
    level: int
    min_key: str
    max_key: str
    entry_count: int
    size_bytes: int

    @property
    def filename(self) -> str:
        return self.path.name

    def iter_records(self) -> Iterator[Record]:
        with self.path.open("rb") as handle:
            for line in handle:
                if not line.strip():
                    continue
                yield Record.from_row(json.loads(line))

    def to_manifest_row(self, base_dir: Path) -> dict[str, Any]:
        return {
            "table_id": self.table_id,
            "path": str(self.path.relative_to(base_dir)),
            "level": self.level,
            "min_key": self.min_key,
            "max_key": self.max_key,
            "entry_count": self.entry_count,
            "size_bytes": self.size_bytes,
        }

    @classmethod
    def from_manifest_row(
        cls, base_dir: Path, row: dict[str, Any]
    ) -> "SSTable":
        return cls(
            table_id=str(row["table_id"]),
            path=base_dir / str(row["path"]),
            level=int(row["level"]),
            min_key=str(row["min_key"]),
            max_key=str(row["max_key"]),
            entry_count=int(row["entry_count"]),
            size_bytes=int(row["size_bytes"]),
        )


def fsync_directory(path: Path) -> None:
    flags = os.O_RDONLY | getattr(os, "O_DIRECTORY", 0)
    descriptor = os.open(path, flags)
    try:
        os.fsync(descriptor)
    finally:
        os.close(descriptor)


class SSTWriter:
    """Write an SSTable to a hidden staging path, then publish atomically."""

    def __init__(
        self,
        final_path: Path,
        table_id: str,
        level: int,
        max_bytes: int | None = None,
    ) -> None:
        self.final_path = final_path
        self.table_id = table_id
        self.level = level
        self.max_bytes = max_bytes
        self.stage_path = final_path.with_name(
            f".{final_path.name}.{uuid.uuid4().hex}.stage"
        )
        self.bytes_written = 0
        self.entry_count = 0
        self.min_key: str | None = None
        self.max_key: str | None = None
        self._handle = self.stage_path.open("xb")
        self._sealed = False
        self._published = False
        self._renamed = False

    @property
    def published(self) -> bool:
        return self._published

    def append(self, record: Record) -> None:
        if self._sealed or self._published:
            raise RuntimeError("writer is already sealed")
        payload = (
            json.dumps(
                record.to_row(),
                ensure_ascii=False,
                separators=(",", ":"),
            ).encode("utf-8")
            + b"\n"
        )
        new_size = self.bytes_written + len(payload)
        if self.max_bytes is not None and new_size > self.max_bytes:
            raise DiskGrowthExceeded(
                f"SSTable would use {new_size} bytes, limit is {self.max_bytes}"
            )
        self._handle.write(payload)
        self.bytes_written = new_size
        self.entry_count += 1
        if self.min_key is None or record.key < self.min_key:
            self.min_key = record.key
        if self.max_key is None or record.key > self.max_key:
            self.max_key = record.key

    def seal(self) -> None:
        if self._published:
            raise RuntimeError("writer is already published")
        if self._sealed:
            return
        self._handle.flush()
        os.fsync(self._handle.fileno())
        self._sealed = True

    def publish(self) -> SSTable:
        if self._published:
            raise RuntimeError("writer is already published")
        self.seal()
        self._handle.close()
        if self.min_key is None:
            self.stage_path.unlink(missing_ok=True)
            raise ValueError("cannot publish an empty SSTable")
        os.replace(self.stage_path, self.final_path)
        self._renamed = True
        fsync_directory(self.final_path.parent)
        self._published = True
        return SSTable(
            table_id=self.table_id,
            path=self.final_path,
            level=self.level,
            min_key=self.min_key,
            max_key=self.max_key,
            entry_count=self.entry_count,
            size_bytes=self.bytes_written,
        )

    def abort(self) -> bool:
        if self._published:
            return False
        if not self._handle.closed:
            try:
                self._handle.close()
            except OSError:
                pass
        target = self.final_path if self._renamed else self.stage_path
        try:
            target.unlink(missing_ok=True)
        except OSError:
            return False
        return True

    def __enter__(self) -> "SSTWriter":
        return self

    def __exit__(self, *_: object) -> None:
        if not self._published:
            self.abort()


def write_sstable(
    base_dir: Path,
    table_id: str,
    records: Iterable[Record],
    level: int,
    max_bytes: int | None = None,
) -> SSTable:
    writer = SSTWriter(
        final_path=base_dir / f"{table_id}.sst",
        table_id=table_id,
        level=level,
        max_bytes=max_bytes,
    )
    try:
        for record in records:
            writer.append(record)
        return writer.publish()
    except BaseException:
        writer.abort()
        raise
