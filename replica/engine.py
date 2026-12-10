from __future__ import annotations

import threading
import time
from dataclasses import dataclass
from typing import Callable, Iterable, Mapping

from .format import DELETE, PUT, Event, SnapshotInfo, SnapshotMismatch, WalFrame, WalReader


class SequenceGap(ValueError):
    """An event sequence was skipped or arrived out of order."""


@dataclass(frozen=True, slots=True)
class QueryResult:
    value: bytes | None
    view_seq: int


@dataclass(frozen=True, slots=True)
class FrameApply:
    applied_events: int
    skipped_duplicates: int
    applied_seq: int


@dataclass(frozen=True, slots=True)
class CatchUpReport:
    frames: int
    events_received: int
    events_applied: int
    duplicate_events_skipped: int
    wire_bytes: int
    start_seq: int
    end_seq: int
    elapsed_seconds: float


@dataclass(frozen=True, slots=True)
class TableDiff:
    primary_rows: int
    replica_rows: int
    matching_rows: int
    stale_value_hits: int
    missing_in_replica: int
    extra_in_replica: int
    duplicate_keys: int

    @property
    def identical(self) -> bool:
        return (
            self.stale_value_hits == 0
            and self.missing_in_replica == 0
            and self.extra_in_replica == 0
            and self.duplicate_keys == 0
            and self.primary_rows == self.replica_rows == self.matching_rows
        )

    @classmethod
    def compare(
        cls,
        primary: Mapping[bytes, bytes],
        replica: Mapping[bytes, bytes],
    ) -> "TableDiff":
        matching = 0
        stale = 0
        extra = 0
        for key, value in replica.items():
            expected = primary.get(key)
            if expected is None:
                if key in primary:
                    stale += 1
                else:
                    extra += 1
            elif expected != value:
                stale += 1
            else:
                matching += 1
        missing = sum(1 for key in primary if key not in replica)
        return cls(
            primary_rows=len(primary),
            replica_rows=len(replica),
            matching_rows=matching,
            stale_value_hits=stale,
            missing_in_replica=missing,
            extra_in_replica=extra,
            duplicate_keys=0,
        )


@dataclass(frozen=True, slots=True)
class ReadView:
    snapshot_id: str
    seq: int
    rows: Mapping[bytes, bytes]

    def get(self, key: bytes) -> bytes | None:
        return self.rows.get(key)

    def items(self):
        return self.rows.items()

    def __len__(self) -> int:
        return len(self.rows)


class Replica:
    """Read-only replica with immutable, atomically swapped read views."""

    def __init__(self, rows: Mapping[bytes, bytes], snapshot: SnapshotInfo) -> None:
        self._snapshot = snapshot
        self._rows: dict[bytes, bytes] = dict(rows)
        self._applied_seq = snapshot.base_seq
        self._state_lock = threading.Lock()
        self._writer_lock = threading.Lock()

    @classmethod
    def from_snapshot(
        cls,
        rows: Mapping[bytes, bytes],
        snapshot: SnapshotInfo,
    ) -> "Replica":
        if len(rows) != snapshot.key_count:
            raise ValueError("snapshot row count mismatch")
        return cls(rows, snapshot)

    @property
    def snapshot_id(self) -> str:
        return self._snapshot.snapshot_id

    @property
    def snapshot_base_seq(self) -> int:
        return self._snapshot.base_seq

    @property
    def snapshot_sha256(self) -> str:
        return self._snapshot.sha256

    @property
    def applied_seq(self) -> int:
        with self._state_lock:
            return self._applied_seq

    @property
    def row_count(self) -> int:
        with self._state_lock:
            return len(self._rows)

    def pin(self) -> ReadView:
        with self._state_lock:
            return ReadView(
                snapshot_id=self._snapshot.snapshot_id,
                seq=self._applied_seq,
                rows=self._rows,
            )

    def query(self, key: bytes) -> bytes | None:
        with self._state_lock:
            return self._rows.get(key)

    def lookup(self, key: bytes) -> QueryResult:
        with self._state_lock:
            return QueryResult(value=self._rows.get(key), view_seq=self._applied_seq)

    def apply_frame(self, events: Iterable[Event]) -> FrameApply:
        batch = tuple(events)
        with self._writer_lock:
            with self._state_lock:
                base_seq = self._applied_seq
                candidate = self._rows.copy()
            next_seq = base_seq + 1
            applied = 0
            skipped = 0
            for event in batch:
                if event.seq <= base_seq:
                    skipped += 1
                    continue
                if event.seq != next_seq:
                    raise SequenceGap(
                        f"expected event sequence {next_seq}, got {event.seq}"
                    )
                if event.op == PUT:
                    assert event.value is not None
                    candidate[event.key] = event.value
                elif event.op == DELETE:
                    candidate.pop(event.key, None)
                else:
                    raise ValueError(f"unsupported event operation {event.op}")
                next_seq += 1
                applied += 1
            if applied:
                with self._state_lock:
                    if self._applied_seq != base_seq:
                        raise RuntimeError("concurrent replica writer detected")
                    self._rows = candidate
                    self._applied_seq = base_seq + applied
            return FrameApply(
                applied_events=applied,
                skipped_duplicates=skipped,
                applied_seq=base_seq + applied,
            )

    def catch_up(
        self,
        wal: WalReader,
        *,
        on_frame: Callable[[WalFrame, "Replica"], None] | None = None,
    ) -> CatchUpReport:
        if wal.info.snapshot_id != self.snapshot_id:
            raise SnapshotMismatch("WAL is anchored to a different snapshot")
        if wal.info.snapshot_sha256 != self.snapshot_sha256:
            raise SnapshotMismatch("WAL snapshot checksum changed")
        if wal.info.base_seq != self.snapshot_base_seq:
            raise SnapshotMismatch("WAL base sequence does not match snapshot")
        start_seq = self.applied_seq
        frames = 0
        received = 0
        applied = 0
        skipped = 0
        wire_bytes = 0
        started = time.perf_counter()
        for frame in wal.iter_frames(after_seq=start_seq):
            outcome = self.apply_frame(frame.events)
            frames += 1
            received += len(frame.events)
            applied += outcome.applied_events
            skipped += outcome.skipped_duplicates
            wire_bytes += frame.wire_bytes
            if on_frame is not None:
                on_frame(frame, self)
        elapsed = time.perf_counter() - started
        return CatchUpReport(
            frames=frames,
            events_received=received,
            events_applied=applied,
            duplicate_events_skipped=skipped,
            wire_bytes=wire_bytes,
            start_seq=start_seq,
            end_seq=self.applied_seq,
            elapsed_seconds=elapsed,
        )


__all__ = [
    "CatchUpReport",
    "FrameApply",
    "QueryResult",
    "ReadView",
    "Replica",
    "SequenceGap",
    "SnapshotMismatch",
    "TableDiff",
]
