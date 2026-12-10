"""SQLite-backed file metadata catalog.

One database directory holds one catalog generation (``old`` or ``new``).
The schema, journal semantics and idempotency rules are identical on both
sides, which is what lets the migration replay the same change stream and
prove byte-level equivalence.
"""

from __future__ import annotations

import os
import sqlite3
import time
from pathlib import Path

from .model import ChangeEvent, FileMetadata
from .paths import canonicalize, split_path, validate_projection

SCHEMA_STATEMENTS = (
    """
    CREATE TABLE IF NOT EXISTS file_metadata (
        file_id INTEGER PRIMARY KEY,
        canonical_path TEXT NOT NULL,
        parent_path TEXT NOT NULL,
        name TEXT NOT NULL,
        size_bytes INTEGER NOT NULL CHECK(size_bytes >= 0),
        inode INTEGER,
        checksum_sha256 TEXT NOT NULL DEFAULT '',
        version INTEGER NOT NULL CHECK(version > 0),
        updated_at_ns INTEGER NOT NULL CHECK(updated_at_ns >= 0),
        deleted INTEGER NOT NULL DEFAULT 0 CHECK(deleted IN (0, 1)),
        op_id TEXT NOT NULL DEFAULT ''
    )
    """,
    """
    CREATE UNIQUE INDEX IF NOT EXISTS ux_file_metadata_active_path
        ON file_metadata(canonical_path) WHERE deleted = 0
    """,
    "CREATE INDEX IF NOT EXISTS ix_file_metadata_parent ON file_metadata(parent_path)",
    "CREATE INDEX IF NOT EXISTS ix_file_metadata_name ON file_metadata(name)",
    "CREATE INDEX IF NOT EXISTS ix_file_metadata_updated ON file_metadata(updated_at_ns)",
    """
    CREATE TABLE IF NOT EXISTS change_journal (
        op_seq INTEGER PRIMARY KEY AUTOINCREMENT,
        source_seq INTEGER,
        op_id TEXT NOT NULL UNIQUE,
        op_type TEXT NOT NULL,
        file_id INTEGER NOT NULL,
        payload_json TEXT NOT NULL,
        created_at_ns INTEGER NOT NULL
    )
    """,
    "CREATE INDEX IF NOT EXISTS ix_change_journal_source_seq ON change_journal(source_seq)",
)

METADATA_COLUMNS = (
    "file_id, canonical_path, parent_path, name, size_bytes, inode, "
    "checksum_sha256, version, updated_at_ns, deleted, op_id"
)


def now_ns() -> int:
    return time.monotonic_ns()


class CatalogStore:
    """A single catalog generation rooted at ``root/side/catalog.db``."""

    def __init__(self, data_dir: str | os.PathLike[str], side: str):
        self.data_dir = Path(data_dir)
        self.side = side
        self.side_dir = self.data_dir / side
        self.side_dir.mkdir(parents=True, exist_ok=True)
        self.db_path = self.side_dir / "catalog.db"
        self.conn = sqlite3.connect(
            str(self.db_path),
            isolation_level=None,
            check_same_thread=False,
        )
        self.conn.row_factory = sqlite3.Row
        self.conn.execute("PRAGMA journal_mode=WAL")
        self.conn.execute("PRAGMA synchronous=NORMAL")
        self.conn.execute("PRAGMA temp_store=MEMORY")
        self.conn.execute("PRAGMA cache_size=-65536")
        self.initialize()

    def initialize(self) -> None:
        self.conn.execute("BEGIN IMMEDIATE")
        try:
            for statement in SCHEMA_STATEMENTS:
                self.conn.execute(statement)
            self.conn.commit()
        except Exception:
            self.conn.rollback()
            raise

    def close(self) -> None:
        self.conn.close()

    # ------------------------------------------------------------------ reads
    def get_by_path(self, path: str) -> FileMetadata | None:
        canonical = canonicalize(path)
        row = self.conn.execute(
            f"SELECT {METADATA_COLUMNS} FROM file_metadata "
            "WHERE canonical_path = ? AND deleted = 0",
            (canonical,),
        ).fetchone()
        return FileMetadata.from_row(tuple(row)) if row is not None else None

    def get_by_id(self, file_id: int, include_deleted: bool = False) -> FileMetadata | None:
        sql = f"SELECT {METADATA_COLUMNS} FROM file_metadata WHERE file_id = ?"
        if not include_deleted:
            sql += " AND deleted = 0"
        row = self.conn.execute(sql, (int(file_id),)).fetchone()
        return FileMetadata.from_row(tuple(row)) if row is not None else None

    def list_by_parent(self, parent_path: str, limit: int = 500) -> list[FileMetadata]:
        parent = canonicalize(parent_path)
        rows = self.conn.execute(
            f"SELECT {METADATA_COLUMNS} FROM file_metadata "
            "WHERE parent_path = ? AND deleted = 0 "
            "ORDER BY canonical_path LIMIT ?",
            (parent, int(limit)),
        ).fetchall()
        return [FileMetadata.from_row(tuple(row)) for row in rows]

    def active_count(self) -> int:
        return self.conn.execute(
            "SELECT count(*) FROM file_metadata WHERE deleted = 0"
        ).fetchone()[0]

    def total_count(self) -> int:
        return self.conn.execute("SELECT count(*) FROM file_metadata").fetchone()[0]

    def journal_size(self) -> int:
        return self.conn.execute(
            "SELECT count(*) FROM change_journal"
        ).fetchone()[0]

    def max_journal_seq(self) -> int:
        row = self.conn.execute(
            "SELECT coalesce(max(source_seq), 0) FROM change_journal"
        ).fetchone()
        return int(row[0])

    # ----------------------------------------------------------------- writes
    def _upsert_row(self, conn: sqlite3.Connection, meta: FileMetadata) -> None:
        meta.validate()
        conn.execute(
            """
            INSERT INTO file_metadata (
                file_id, canonical_path, parent_path, name, size_bytes, inode,
                checksum_sha256, version, updated_at_ns, deleted, op_id
            ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
            ON CONFLICT(file_id) DO UPDATE SET
                canonical_path = excluded.canonical_path,
                parent_path = excluded.parent_path,
                name = excluded.name,
                size_bytes = excluded.size_bytes,
                inode = excluded.inode,
                checksum_sha256 = excluded.checksum_sha256,
                version = excluded.version,
                updated_at_ns = excluded.updated_at_ns,
                deleted = excluded.deleted,
                op_id = excluded.op_id
            """,
            meta.as_row(),
        )

    def _tombstone_row(self, conn: sqlite3.Connection, meta: FileMetadata) -> None:
        conn.execute(
            "UPDATE file_metadata SET deleted = 1, op_id = ?, "
            "updated_at_ns = ?, version = ? WHERE file_id = ?",
            (meta.op_id, meta.updated_at_ns, meta.version, meta.file_id),
        )

    def _insert_journal(self, conn: sqlite3.Connection, event: ChangeEvent) -> bool:
        """Append an event. Returns False when the op_id was already applied."""
        existing = conn.execute(
            "SELECT 1 FROM change_journal WHERE op_id = ?", (event.op_id,)
        ).fetchone()
        if existing is not None:
            return False
        conn.execute(
            """
            INSERT INTO change_journal (
                source_seq, op_id, op_type, file_id, payload_json, created_at_ns
            ) VALUES (?, ?, ?, ?, ?, ?)
            """,
            (
                event.source_seq,
                event.op_id,
                event.op_type,
                event.file_id,
                event.payload_json(),
                event.created_at_ns,
            ),
        )
        return True

    def apply_event(self, event: ChangeEvent) -> bool:
        """Idempotently apply one journaled event inside one transaction."""
        meta = event.to_metadata()
        meta.validate()
        conn = self.conn
        conn.execute("BEGIN IMMEDIATE")
        try:
            if not self._insert_journal(conn, event):
                conn.rollback()
                return False
            if event.op_type == "upsert":
                self._upsert_row(conn, meta)
            elif event.op_type == "delete":
                self._tombstone_row(conn, meta)
            else:
                raise ValueError(f"unknown op_type: {event.op_type}")
            conn.commit()
            return True
        except Exception:
            conn.rollback()
            raise

    def apply_events_batch(self, events: list[ChangeEvent]) -> int:
        """Apply many events in a single transaction; returns newly applied count."""
        if not events:
            return 0
        conn = self.conn
        conn.execute("BEGIN IMMEDIATE")
        applied = 0
        try:
            for event in events:
                if not self._insert_journal(conn, event):
                    continue
                meta = event.to_metadata()
                meta.validate()
                if event.op_type == "upsert":
                    self._upsert_row(conn, meta)
                elif event.op_type == "delete":
                    self._tombstone_row(conn, meta)
                else:
                    raise ValueError(f"unknown op_type: {event.op_type}")
                applied += 1
            conn.commit()
            return applied
        except Exception:
            conn.rollback()
            raise

    def bulk_seed(self, rows: list[FileMetadata]) -> int:
        """Fast-path initial load; rows are validated but not re-journaled."""
        if not rows:
            return 0
        conn = self.conn
        conn.execute("BEGIN IMMEDIATE")
        try:
            conn.executemany(
                "INSERT INTO file_metadata (" + METADATA_COLUMNS + ") "
                "VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
                [row.as_row() for row in rows],
            )
            conn.commit()
            return len(rows)
        except Exception:
            conn.rollback()
            raise

    # ------------------------------------------------------- snapshot/cloning
    def hot_copy_to(self, target_path: str | os.PathLike[str]) -> Path:
        """Online consistent snapshot via the SQLite backup API."""
        target = Path(target_path)
        target.parent.mkdir(parents=True, exist_ok=True)
        dest = sqlite3.connect(str(target))
        try:
            self.conn.backup(dest)
        finally:
            dest.close()
        return target

    def checkpoint_wal(self) -> None:
        self.conn.execute("PRAGMA wal_checkpoint(TRUNCATE)")

    def file_bytes(self) -> int:
        self.checkpoint_wal()
        total = 0
        for entry in self.side_dir.iterdir():
            if entry.name.startswith("catalog.db"):
                total += entry.stat().st_size
        return total

    # ------------------------------------------------------------ verification
    def iter_active_rows(self, batch_size: int = 10000):
        cursor = self.conn.execute(
            f"SELECT {METADATA_COLUMNS} FROM file_metadata "
            "WHERE deleted = 0 ORDER BY file_id"
        )
        while True:
            batch = cursor.fetchmany(batch_size)
            if not batch:
                break
            for row in batch:
                yield FileMetadata.from_row(tuple(row))

    def verify_projections(self) -> dict[str, int]:
        """Check every row's path columns against the lexical rules."""
        errors = 0
        checked = 0
        rows = self.conn.execute(
            f"SELECT {METADATA_COLUMNS} FROM file_metadata"
        ).fetchall()
        for row in rows:
            meta = FileMetadata.from_row(tuple(row))
            checked += 1
            try:
                meta.validate()
            except ValueError:
                errors += 1
        return {"checked_rows": checked, "path_projection_errors": errors}

    def active_path_map(self) -> dict[str, FileMetadata]:
        return {meta.canonical_path: meta for meta in self.iter_active_rows()}

    def snapshot_paths(self) -> tuple[set[str], set[int]]:
        rows = self.conn.execute(
            "SELECT canonical_path, file_id FROM file_metadata WHERE deleted = 0"
        ).fetchall()
        return {row[0] for row in rows}, {row[1] for row in rows}

    def journal_events_after_seq(
        self, source_seq: int, limit: int = 1000
    ) -> list[ChangeEvent]:
        rows = self.conn.execute(
            "SELECT op_seq, source_seq, op_id, op_type, file_id, "
            "payload_json, created_at_ns FROM change_journal "
            "WHERE source_seq > ? ORDER BY source_seq LIMIT ?",
            (int(source_seq), int(limit)),
        ).fetchall()
        return [ChangeEvent.from_journal_row(tuple(row)) for row in rows]

    def all_journal_events(self) -> list[ChangeEvent]:
        rows = self.conn.execute(
            "SELECT op_seq, source_seq, op_id, op_type, file_id, "
            "payload_json, created_at_ns FROM change_journal ORDER BY op_seq"
        ).fetchall()
        return [ChangeEvent.from_journal_row(tuple(row)) for row in rows]

    def corrupt_path(self, file_id: int) -> None:
        """Test hook: break a stored path to prove cutover gates catch it."""
        self.conn.execute("BEGIN IMMEDIATE")
        try:
            self.conn.execute(
                "UPDATE file_metadata SET canonical_path = ? WHERE file_id = ?",
                ("/data/corrupt/../escape" + str(file_id), int(file_id)),
            )
            self.conn.commit()
        except Exception:
            self.conn.rollback()
            raise
