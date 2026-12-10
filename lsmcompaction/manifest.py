"""Crash-safe manifest persistence."""

from __future__ import annotations

import json
import os
import uuid
from pathlib import Path

from .sst import SSTable, fsync_directory


class ManifestStore:
    def __init__(self, base_dir: Path) -> None:
        self.base_dir = base_dir
        self.path = base_dir / "MANIFEST.json"
        self.base_dir.mkdir(parents=True, exist_ok=True)

    def load(self) -> tuple[int, tuple[SSTable, ...], int]:
        if not self.path.exists():
            return 0, (), 1
        with self.path.open("r", encoding="utf-8") as handle:
            row = json.load(handle)
        revision = int(row.get("revision", 0))
        tables = tuple(
            SSTable.from_manifest_row(self.base_dir, item)
            for item in row.get("tables", [])
        )
        if "next_sequence" in row:
            next_sequence = int(row["next_sequence"])
        else:
            highest = max(
                (
                    record.seq
                    for table in tables
                    for record in table.iter_records()
                ),
                default=0,
            )
            next_sequence = highest + 1
        return revision, tables, next_sequence

    def save(
        self,
        revision: int,
        tables: tuple[SSTable, ...],
        next_sequence: int,
    ) -> None:
        payload = {
            "format": 1,
            "revision": revision,
            "next_sequence": next_sequence,
            "tables": [
                table.to_manifest_row(self.base_dir) for table in tables
            ],
        }
        encoded = json.dumps(
            payload, ensure_ascii=False, sort_keys=True, indent=2
        ).encode("utf-8")
        stage = self.base_dir / f".MANIFEST.{uuid.uuid4().hex}.stage"
        try:
            descriptor = os.open(
                stage,
                os.O_WRONLY | os.O_CREAT | os.O_EXCL,
                0o644,
            )
            with os.fdopen(descriptor, "wb") as handle:
                handle.write(encoded)
                handle.flush()
                os.fsync(handle.fileno())
            os.replace(stage, self.path)
            fsync_directory(self.base_dir)
        except BaseException:
            try:
                stage.unlink(missing_ok=True)
            except OSError:
                pass
            raise
