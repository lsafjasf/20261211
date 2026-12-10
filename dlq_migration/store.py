"""SQLite 存储层：死信主表 + outbox 变更日志 + 迁移检查点。

关键不变式：主表写入与 outbox 追加在同一事务提交，
保证迁移期间新增死信"立即被追踪"，不存在漏记窗口。
"""

from __future__ import annotations

import json
import sqlite3
import time
from typing import Iterable, List, Optional, Tuple

from .models import DeadLetterRecord

_SCHEMA = """
CREATE TABLE IF NOT EXISTS dead_letters (
    record_id          TEXT PRIMARY KEY,
    payload            BLOB NOT NULL,
    retention_deadline INTEGER NOT NULL,
    redelivery_count   INTEGER NOT NULL,
    source_labels      TEXT NOT NULL,
    created_at         REAL NOT NULL,
    updated_at         REAL NOT NULL
);
CREATE TABLE IF NOT EXISTS outbox (
    seq       INTEGER PRIMARY KEY AUTOINCREMENT,
    record_id TEXT NOT NULL,
    op        TEXT NOT NULL CHECK (op IN ('upsert', 'delete'))
);
CREATE TABLE IF NOT EXISTS checkpoints (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);
"""


def _row_to_record(row: tuple) -> DeadLetterRecord:
    return DeadLetterRecord(
        record_id=row[0],
        payload=bytes(row[1]),
        retention_deadline=row[2],
        redelivery_count=row[3],
        source_labels=json.loads(row[4]),
        created_at=row[5],
        updated_at=row[6],
    )


class DeadLetterStore:
    def __init__(self, path: str):
        self._conn = sqlite3.connect(path)
        self._conn.execute("PRAGMA journal_mode=WAL")
        self._conn.execute("PRAGMA synchronous=NORMAL")
        self._conn.executescript(_SCHEMA)

    def close(self) -> None:
        self._conn.close()

    # ---- 写入（源端：同事务写 outbox；目标端：只写主表） ----

    def upsert_many(self, records: Iterable[DeadLetterRecord], track: bool) -> int:
        rows = [
            (r.record_id, r.payload, r.retention_deadline, r.redelivery_count,
             r.labels_json(), r.created_at, r.updated_at)
            for r in records
        ]
        if not rows:
            return 0
        with self._conn:
            self._conn.executemany(
                "INSERT OR REPLACE INTO dead_letters VALUES (?,?,?,?,?,?,?)", rows
            )
            if track:
                self._conn.executemany(
                    "INSERT INTO outbox(record_id, op) VALUES (?, 'upsert')",
                    [(r[0],) for r in rows],
                )
        return len(rows)

    def delete_many(self, record_ids: Iterable[str], track: bool) -> int:
        ids = list(record_ids)
        if not ids:
            return 0
        with self._conn:
            self._conn.executemany(
                "DELETE FROM dead_letters WHERE record_id = ?", [(i,) for i in ids]
            )
            if track:
                self._conn.executemany(
                    "INSERT INTO outbox(record_id, op) VALUES (?, 'delete')",
                    [(i,) for i in ids],
                )
        return len(ids)

    # ---- 读取 ----

    def count(self) -> int:
        return self._conn.execute("SELECT COUNT(*) FROM dead_letters").fetchone()[0]

    def scan_chunk(self, after_id: str, limit: int) -> List[DeadLetterRecord]:
        cur = self._conn.execute(
            "SELECT * FROM dead_letters WHERE record_id > ? ORDER BY record_id LIMIT ?",
            (after_id, limit),
        )
        return [_row_to_record(r) for r in cur.fetchall()]

    def get_many(self, record_ids: Iterable[str]) -> List[DeadLetterRecord]:
        ids = list(record_ids)
        if not ids:
            return []
        marks = ",".join("?" * len(ids))
        cur = self._conn.execute(f"SELECT * FROM dead_letters WHERE record_id IN ({marks})", ids)
        return [_row_to_record(r) for r in cur.fetchall()]

    def iter_hashes(self, chunk: int = 4096) -> Iterable[Tuple[str, str, int]]:
        """流式产出 (record_id, content_hash, redelivery_count)，供全量对账。"""
        after = ""
        while True:
            recs = self.scan_chunk(after, chunk)
            if not recs:
                return
            for r in recs:
                yield r.record_id, r.content_hash(), r.redelivery_count
            after = recs[-1].record_id

    # ---- outbox ----

    def max_outbox_seq(self) -> int:
        row = self._conn.execute("SELECT COALESCE(MAX(seq), 0) FROM outbox").fetchone()
        return row[0]

    def drain_outbox(self, after_seq: int, limit: int) -> List[Tuple[int, str, str]]:
        cur = self._conn.execute(
            "SELECT seq, record_id, op FROM outbox WHERE seq > ? ORDER BY seq LIMIT ?",
            (after_seq, limit),
        )
        return cur.fetchall()

    # ---- 检查点 ----

    def save_checkpoint(self, key: str, value: str) -> None:
        with self._conn:
            self._conn.execute(
                "INSERT OR REPLACE INTO checkpoints VALUES (?, ?)", (key, value)
            )

    def load_checkpoint(self, key: str) -> Optional[str]:
        row = self._conn.execute(
            "SELECT value FROM checkpoints WHERE key = ?", (key,)
        ).fetchone()
        return row[0] if row else None


def new_record(record_id: str, payload: bytes, retention_deadline: int,
               redelivery_count: int, source_labels: dict) -> DeadLetterRecord:
    now = time.time()
    return DeadLetterRecord(record_id, payload, retention_deadline,
                            redelivery_count, source_labels, now, now)
