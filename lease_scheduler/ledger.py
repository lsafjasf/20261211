from __future__ import annotations

import os
import sqlite3
import time
from collections.abc import Iterable, Sequence
from pathlib import Path

from .models import LedgerStats, TaskLease, TaskSpec


class LeaseConflict(RuntimeError):
    pass


SCHEMA = """
CREATE TABLE IF NOT EXISTS task_leases (
    task_id           TEXT NOT NULL,
    idempotency_key   TEXT NOT NULL PRIMARY KEY,
    window_start      REAL NOT NULL,
    window_end        REAL NOT NULL,
    payload           TEXT NOT NULL DEFAULT '',
    state             TEXT NOT NULL DEFAULT 'ready',
    assigned_cluster  TEXT,
    lease_seq         INTEGER NOT NULL DEFAULT 0,
    submitted_at      REAL NOT NULL,
    dispatched_at     REAL,
    missed_at         REAL,
    last_error        TEXT,
    CHECK (window_end >= window_start),
    CHECK (state IN ('ready', 'dispatched', 'missed'))
);

CREATE INDEX IF NOT EXISTS task_leases_ready_idx
    ON task_leases (state, window_start, window_end, submitted_at);

CREATE INDEX IF NOT EXISTS task_leases_cluster_idx
    ON task_leases (assigned_cluster, dispatched_at)
    WHERE assigned_cluster IS NOT NULL;
"""


class LeaseLedger:
    """Durable lease ledger shared by every scheduler cluster.

    The ledger is the coordination point for the migration. A unique
    idempotency key preserves at-most-once assignment, while a short
    ``BEGIN IMMEDIATE`` transaction serializes claims across processes.
    """

    def __init__(self, path: str | Path, *, timeout_seconds: float = 30.0) -> None:
        self.path = str(path)
        self.timeout_seconds = timeout_seconds
        if self.path != ":memory:":
            Path(self.path).parent.mkdir(parents=True, exist_ok=True)
        conn = self._connect()
        try:
            conn.execute("PRAGMA journal_mode=WAL")
            conn.execute("PRAGMA synchronous=FULL")
            conn.executescript(SCHEMA)
        finally:
            conn.close()

    def _connect(self) -> sqlite3.Connection:
        conn = sqlite3.connect(
            self.path,
            timeout=self.timeout_seconds,
            isolation_level=None,
        )
        conn.row_factory = sqlite3.Row
        conn.execute(f"PRAGMA busy_timeout={int(self.timeout_seconds * 1000)}")
        return conn

    def submit(self, spec: TaskSpec, *, now: float | None = None) -> bool:
        return self.submit_many([spec], now=now) == 1

    def submit_many(
        self,
        specs: Iterable[TaskSpec],
        *,
        now: float | None = None,
    ) -> int:
        prepared = list(specs)
        for spec in prepared:
            spec.validate()
        submitted_at = time.time() if now is None else now
        rows = [
            (
                spec.task_id,
                spec.resolved_idempotency_key(),
                spec.window_start,
                spec.window_end,
                spec.payload,
                submitted_at,
            )
            for spec in prepared
        ]
        if not rows:
            return 0

        conn = self._connect()
        try:
            conn.execute("BEGIN IMMEDIATE")
            before = conn.execute("SELECT COUNT(*) FROM task_leases").fetchone()[0]
            conn.executemany(
                """
                INSERT OR IGNORE INTO task_leases
                    (task_id, idempotency_key, window_start, window_end,
                     payload, submitted_at)
                VALUES (?, ?, ?, ?, ?, ?)
                """,
                rows,
            )
            after = conn.execute("SELECT COUNT(*) FROM task_leases").fetchone()[0]
            conn.execute("COMMIT")
        except Exception:
            conn.execute("ROLLBACK")
            raise
        finally:
            conn.close()
        return after - before

    def claim_due(
        self,
        *,
        cluster_id: str,
        now: float,
        limit: int = 512,
    ) -> list[TaskLease]:
        if not cluster_id:
            raise ValueError("cluster_id must not be empty")
        if limit < 1:
            raise ValueError("limit must be positive")

        conn = self._connect()
        try:
            conn.execute("BEGIN IMMEDIATE")
            rows = conn.execute(
                """
                SELECT rowid, task_id, idempotency_key, window_start, window_end,
                       payload, state, assigned_cluster, lease_seq, submitted_at,
                       dispatched_at, missed_at, last_error
                FROM task_leases
                WHERE state = 'ready'
                  AND window_start <= ?
                  AND window_end >= ?
                ORDER BY window_start, submitted_at
                LIMIT ?
                """,
                (now, now, limit),
            ).fetchall()
            if not rows:
                conn.execute("COMMIT")
                return []

            rowids = [row["rowid"] for row in rows]
            placeholders = ",".join("?" for _ in rowids)
            updated = conn.execute(
                f"""
                UPDATE task_leases
                SET state = 'dispatched',
                    assigned_cluster = ?,
                    lease_seq = lease_seq + 1,
                    dispatched_at = ?
                WHERE state = 'ready'
                  AND rowid IN ({placeholders})
                """,
                (cluster_id, now, *rowids),
            ).rowcount
            if updated != len(rows):
                raise LeaseConflict(
                    f"atomic claim matched {updated} of {len(rows)} selected leases"
                )

            claimed = conn.execute(
                f"""
                SELECT task_id, idempotency_key, window_start, window_end,
                       payload, state, assigned_cluster, lease_seq, submitted_at,
                       dispatched_at, missed_at, last_error
                FROM task_leases
                WHERE rowid IN ({placeholders})
                """,
                rowids,
            ).fetchall()
            conn.execute("COMMIT")
        except Exception:
            conn.execute("ROLLBACK")
            raise
        finally:
            conn.close()
        return [TaskLease.from_row(row) for row in claimed]

    def expire_missed(self, *, now: float) -> int:
        conn = self._connect()
        try:
            conn.execute("BEGIN IMMEDIATE")
            changed = conn.execute(
                """
                UPDATE task_leases
                SET state = 'missed', missed_at = ?
                WHERE state = 'ready' AND window_end < ?
                """,
                (now, now),
            ).rowcount
            conn.execute("COMMIT")
        except Exception:
            conn.execute("ROLLBACK")
            raise
        finally:
            conn.close()
        return changed

    def record_error(self, lease: TaskLease, message: str) -> None:
        conn = self._connect()
        try:
            conn.execute(
                """
                UPDATE task_leases
                SET last_error = ?
                WHERE idempotency_key = ?
                  AND state = 'dispatched'
                  AND assigned_cluster = ?
                  AND lease_seq = ?
                """,
                (
                    message[:512],
                    lease.idempotency_key,
                    lease.assigned_cluster,
                    lease.lease_seq,
                ),
            )
        finally:
            conn.close()

    def next_window_start(self) -> float | None:
        conn = self._connect()
        try:
            row = conn.execute(
                """
                SELECT MIN(window_start)
                FROM task_leases
                WHERE state = 'ready' AND window_end >= ?
                """,
                (time.time(),),
            ).fetchone()
        finally:
            conn.close()
        return None if row is None else row[0]

    def stats(self) -> LedgerStats:
        conn = self._connect()
        try:
            counts = {
                row["state"]: row["count"]
                for row in conn.execute(
                    "SELECT state, COUNT(*) AS count FROM task_leases GROUP BY state"
                ).fetchall()
            }
            duplicate_claims = conn.execute(
                """
                SELECT COUNT(*)
                FROM task_leases
                WHERE state = 'dispatched' AND lease_seq > 1
                """
            ).fetchone()[0]
            max_lateness = conn.execute(
                """
                SELECT COALESCE(MAX(dispatched_at - window_start), 0.0)
                FROM task_leases
                WHERE state = 'dispatched'
                """
            ).fetchone()[0]
            clusters = tuple(
                row[0]
                for row in conn.execute(
                    """
                    SELECT DISTINCT assigned_cluster
                    FROM task_leases
                    WHERE assigned_cluster IS NOT NULL
                    ORDER BY assigned_cluster
                    """
                ).fetchall()
            )
        finally:
            conn.close()

        total = sum(counts.values())
        missed = counts.get("missed", 0)
        return LedgerStats(
            total=total,
            ready=counts.get("ready", 0),
            dispatched=counts.get("dispatched", 0),
            missed=missed,
            duplicate_claims=duplicate_claims,
            max_lateness_seconds=float(max_lateness),
            missed_rate=(missed / total) if total else 0.0,
            clusters=clusters,
        )

    def count_ready(self, *, now: float | None = None) -> int:
        conn = self._connect()
        try:
            if now is None:
                row = conn.execute(
                    "SELECT COUNT(*) FROM task_leases WHERE state = 'ready'"
                ).fetchone()
            else:
                row = conn.execute(
                    """
                    SELECT COUNT(*)
                    FROM task_leases
                    WHERE state = 'ready' AND window_end >= ?
                    """,
                    (now,),
                ).fetchone()
        finally:
            conn.close()
        return row[0]
