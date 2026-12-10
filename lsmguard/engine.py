"""LSM point-lookup engine with corruption-safe summary handling."""

from __future__ import annotations

import os
import queue
import re
import struct
import threading
import time
from dataclasses import dataclass
from pathlib import Path
from typing import Iterable

from .budget import ReadBudget
from .codec import Record, crc32
from .errors import DataCorruptionError
from .metrics import CpuThrottle, EngineCounters, LatencyRecorder
from .sstable import (
    DEFAULT_BLOCK_SIZE,
    SSTableReader,
    write_sstable,
)

WAL_MAGIC = b"LSMWAL03"
WAL_HEADER = struct.Struct("<8sI")
WAL_RECORD = struct.Struct("<IIBI")
TABLE_RE = re.compile(r"^sst-(\d{16})\.sst$")


@dataclass(frozen=True)
class EngineOptions:
    block_size: int = DEFAULT_BLOCK_SIZE
    bits_per_key: int = 8
    auto_flush_bytes: int = 8 * 1024 * 1024
    read_memory_limit: int = 512 * 1024 * 1024
    auto_repair: bool = True
    repair_cpu_ratio: float = 0.18
    wal_sync: bool = False


def _wal_bytes(record: Record) -> bytes:
    prefix = struct.pack("<IIB", len(record.key), len(record.value), record.tombstone)
    body = prefix + record.key + record.value
    return WAL_RECORD.pack(
        len(record.key), len(record.value), record.tombstone, crc32(body)
    ) + record.key + record.value


class LSMEngine:
    """A compact LSM store optimized for reliable point reads."""

    def __init__(
        self, path: str | os.PathLike[str], options: EngineOptions | None = None
    ):
        self.path = Path(path)
        self.path.mkdir(parents=True, exist_ok=True)
        self.options = options or EngineOptions()
        self._lock = threading.RLock()
        self._budget = ReadBudget(self.options.read_memory_limit)
        self._readers: list[SSTableReader] = []
        self._readers_by_path: dict[Path, SSTableReader] = {}
        self._memtable: dict[bytes, Record] = {}
        self._memtable_bytes = 0
        self._next_table_id = 1
        self._closing = False
        self._latency = LatencyRecorder()
        self._counters = {
            name: 0 for name in EngineCounters.__dataclass_fields__
        }
        self._recorded_corruption: set[Path] = set()
        self._queued_repairs: set[Path] = set()
        self._repair_lock = threading.Lock()
        self._thread_lock = threading.Lock()
        self._repair_queue: queue.Queue[Path | None] = queue.Queue()
        self._repair_thread: threading.Thread | None = None
        self._repair_reports: list[dict[str, object]] = []
        self._last_write_stats = None
        self._wal = None

        try:
            self._load_tables()
            self._wal_path = self.path / "wal.log"
            self._wal = self._open_wal()
            self._replay_wal()
        except BaseException:
            for reader in self._readers:
                reader.close()
            if self._wal is not None:
                self._wal.close()
            raise
        if self.options.auto_repair:
            self._ensure_repair_thread()
            for reader in self._readers:
                if reader.summary_needs_repair:
                    self._schedule_repair(reader)

    def _table_path(self, table_id: int) -> Path:
        return self.path / f"sst-{table_id:016d}.sst"

    def _load_tables(self) -> None:
        found: list[tuple[int, Path]] = []
        for child in self.path.iterdir():
            match = TABLE_RE.match(child.name)
            if match and child.is_file():
                found.append((int(match.group(1)), child))
        found.sort()
        for table_id, path in found:
            reader = SSTableReader(
                path,
                expected_table_id=table_id,
                read_memory_limit=self.options.read_memory_limit,
                budget=self._budget,
            )
            self._readers.append(reader)
            self._readers_by_path[path] = reader
            self._next_table_id = max(self._next_table_id, table_id + 1)
        self._readers.reverse()

    def _open_wal(self):
        fresh = not self._wal_path.exists()
        stream = open(self._wal_path, "r+b" if not fresh else "w+b")
        if fresh or self._wal_path.stat().st_size == 0:
            stream.write(WAL_HEADER.pack(WAL_MAGIC, 3))
            stream.flush()
            if self.options.wal_sync:
                os.fsync(stream.fileno())
            return stream
        stream.seek(0)
        raw = stream.read(WAL_HEADER.size)
        if len(raw) != WAL_HEADER.size:
            raise DataCorruptionError("truncated WAL header")
        magic, version = WAL_HEADER.unpack(raw)
        if magic != WAL_MAGIC or version != 3:
            raise DataCorruptionError("unsupported WAL")
        return stream

    def _replay_wal(self) -> None:
        self._wal.seek(WAL_HEADER.size)
        while True:
            header = self._wal.read(WAL_RECORD.size)
            if not header:
                break
            if len(header) != WAL_RECORD.size:
                break
            key_len, value_len, flags, expected_crc = WAL_RECORD.unpack(header)
            if key_len <= 0 or key_len > 16 * 1024 * 1024:
                raise DataCorruptionError("invalid WAL key length")
            if flags & ~1:
                raise DataCorruptionError("unknown WAL record flags")
            body = self._wal.read(key_len + value_len)
            if len(body) != key_len + value_len:
                break
            prefix = struct.pack("<IIB", key_len, value_len, flags)
            if crc32(prefix + body) != expected_crc:
                raise DataCorruptionError("WAL record checksum mismatch")
            key, value = body[:key_len], body[key_len:]
            record = Record(key, value, bool(flags & 1))
            self._memtable[key] = record
            self._memtable_bytes += 16 + len(key) + len(value)
        self._wal.seek(0, os.SEEK_END)

    def _append_wal(self, record: Record) -> None:
        self._wal.write(_wal_bytes(record))
        self._wal.flush()
        if self.options.wal_sync:
            os.fsync(self._wal.fileno())

    def _truncate_wal(self) -> None:
        self._wal.seek(0)
        self._wal.truncate()
        self._wal.write(WAL_HEADER.pack(WAL_MAGIC, 3))
        self._wal.flush()
        if self.options.wal_sync:
            os.fsync(self._wal.fileno())

    def _bump(self, name: str, amount: int = 1) -> None:
        self._counters[name] += amount

    @staticmethod
    def _check_key(key: bytes) -> bytes:
        if not isinstance(key, (bytes, bytearray, memoryview)):
            raise TypeError("key must be bytes-like")
        key = bytes(key)
        if not key:
            raise ValueError("empty keys are not supported")
        if len(key) > 16 * 1024 * 1024:
            raise ValueError("key is too large")
        return key

    @staticmethod
    def _check_value(value: bytes) -> bytes:
        if not isinstance(value, (bytes, bytearray, memoryview)):
            raise TypeError("value must be bytes-like")
        value = bytes(value)
        if len(value) > 64 * 1024 * 1024:
            raise ValueError("value is too large")
        return value

    def put(self, key: bytes, value: bytes) -> None:
        key = self._check_key(key)
        value = self._check_value(value)
        with self._lock:
            if self._closing:
                raise RuntimeError("engine is closed")
            self._store_memtable(Record(key, value))
            if self._memtable_bytes >= self.options.auto_flush_bytes:
                self.flush()

    def delete(self, key: bytes) -> None:
        key = self._check_key(key)
        with self._lock:
            if self._closing:
                raise RuntimeError("engine is closed")
            self._store_memtable(Record(key, b"", True))
            if self._memtable_bytes >= self.options.auto_flush_bytes:
                self.flush()

    def _store_memtable(self, record: Record) -> None:
        old = self._memtable.get(record.key)
        if old is not None:
            self._memtable_bytes -= 16 + len(old.key) + len(old.value)
        self._append_wal(record)
        self._memtable[record.key] = record
        self._memtable_bytes += 16 + len(record.key) + len(record.value)

    def _open_reader(self, path: Path, table_id: int) -> SSTableReader:
        reader = SSTableReader(
            path,
            expected_table_id=table_id,
            read_memory_limit=self.options.read_memory_limit,
            budget=self._budget,
        )
        self._readers.insert(0, reader)
        self._readers_by_path[path] = reader
        if reader.summary_needs_repair:
            self._mark_corrupt(path)
            if self.options.auto_repair:
                self._schedule_repair(reader)
        return reader

    def _write_table(self, records: list[Record]) -> None:
        table_id = self._next_table_id
        path = self._table_path(table_id)
        stats = write_sstable(
            path,
            records,
            table_id=table_id,
            block_size=self.options.block_size,
            bits_per_key=self.options.bits_per_key,
        )
        self._last_write_stats = stats
        self._next_table_id += 1
        self._open_reader(path, table_id)

    def flush(self) -> bool:
        with self._lock:
            if self._closing:
                raise RuntimeError("engine is closed")
            if not self._memtable:
                return False
            records = sorted(self._memtable.values(), key=lambda record: record.key)
            self._write_table(records)
            self._memtable.clear()
            self._memtable_bytes = 0
            self._truncate_wal()
            return True

    def bulk_load(
        self, items: Iterable[Record | tuple[bytes, bytes]]
    ) -> None:
        records: list[Record] = []
        for item in items:
            if isinstance(item, Record):
                key = self._check_key(item.key)
                value = self._check_value(item.value)
                records.append(Record(key, value, item.tombstone))
            else:
                key, value = item
                records.append(
                    Record(self._check_key(key), self._check_value(value))
                )
        if not records:
            return
        deduplicated = {record.key: record for record in records}
        records = list(deduplicated.values())
        with self._lock:
            if self._closing:
                raise RuntimeError("engine is closed")
            if self._memtable:
                self.flush()
            self._write_table(records)

    def get(self, key: bytes) -> bytes | None:
        key = self._check_key(key)
        started = time.perf_counter_ns()
        try:
            with self._lock:
                if self._closing:
                    raise RuntimeError("engine is closed")
                self._bump("lookups")
                mem_record = self._memtable.get(key)
                if mem_record is not None:
                    self._bump("memtable_hits")
                    if mem_record.tombstone:
                        self._bump("tombstones")
                        return None
                    self._bump("existing_hits")
                    return mem_record.value

                for reader in self._readers:
                    summary_available = reader.summary is not None
                    if reader.summary_needs_repair:
                        self._mark_corrupt(reader.path)
                        if self.options.auto_repair:
                            self._schedule_repair(reader)
                    trace = reader.point_lookup(key)
                    if trace.summary_used:
                        self._bump("summary_queries")
                        if trace.found and not trace.tombstone:
                            self._bump("existing_summary_hits")
                            if trace.summary_positive:
                                self._bump("existing_summary_positive")
                    else:
                        self._bump("fallback_queries")
                    if trace.found:
                        if trace.tombstone:
                            self._bump("tombstones")
                            return None
                        self._bump("existing_hits")
                        if not trace.summary_used:
                            self._bump("existing_fallback_hits")
                            if summary_available:
                                self._bump("existing_healthy_fallback_hits")
                        return trace.value
                self._bump("missing")
                return None
        finally:
            self._latency.observe_ns(time.perf_counter_ns() - started)

    def _mark_corrupt(self, path: Path) -> None:
        if path not in self._recorded_corruption:
            self._recorded_corruption.add(path)
            self._bump("summary_corruptions")

    def _ensure_repair_thread(self) -> None:
        with self._thread_lock:
            if self._repair_thread is not None:
                return
            self._repair_thread = threading.Thread(
                target=self._repair_worker,
                name="lsmguard-summary-repair",
                daemon=True,
            )
            self._repair_thread.start()

    def _schedule_repair(self, reader: SSTableReader) -> None:
        if not self.options.auto_repair or self._closing:
            return
        self._ensure_repair_thread()
        if reader.path in self._queued_repairs:
            return
        self._queued_repairs.add(reader.path)
        self._repair_queue.put(reader.path)

    def _rebuild_reader_for_path(
        self, path: Path, cpu_ratio: float | None = None
    ) -> dict[str, object]:
        with self._repair_lock:
            with self._lock:
                reader = self._readers_by_path.get(path)
            if reader is None:
                return {"path": str(path), "error": "reader is closed"}
            if not reader.summary_needs_repair:
                return {"path": str(path), "skipped": "summary is healthy"}
            ratio = self.options.repair_cpu_ratio if cpu_ratio is None else cpu_ratio
            throttle = CpuThrottle(ratio)
            started = time.monotonic()

            def on_block() -> None:
                if self._closing:
                    raise RuntimeError("engine closed during summary rebuild")
                throttle.after_chunk()

            try:
                summary_bytes = reader.rebuild_summary(on_block=on_block)
            except BaseException as exc:
                self._bump("rebuild_failures")
                report = {
                    "path": str(path),
                    "error": f"{type(exc).__name__}: {exc}",
                    "elapsed_ms": (time.monotonic() - started) * 1000.0,
                    "cpu_fraction": throttle.cpu_fraction,
                }
            else:
                self._bump("rebuilds")
                report = {
                    "path": str(path),
                    "summary_bytes": summary_bytes,
                    "elapsed_ms": (time.monotonic() - started) * 1000.0,
                    "cpu_fraction": throttle.cpu_fraction,
                    "status": reader.summary_status,
                }
            with self._lock:
                self._repair_reports.append(report)
            return report

    def _repair_worker(self) -> None:
        while True:
            path = self._repair_queue.get()
            try:
                if path is None:
                    return
                if self._closing:
                    continue
                self._rebuild_reader_for_path(path)
            finally:
                if path is not None:
                    self._queued_repairs.discard(path)
                self._repair_queue.task_done()

    def rebuild_all_summaries(
        self, *, cpu_ratio: float | None = None
    ) -> list[dict[str, object]]:
        """Synchronously repair every unavailable or degraded summary."""

        with self._lock:
            paths = [
                reader.path
                for reader in self._readers
                if reader.summary_needs_repair
            ]
        reports = []
        for path in paths:
            reports.append(self._rebuild_reader_for_path(path, cpu_ratio))
        return reports

    def wait_for_repairs(self, timeout: float = 30.0) -> bool:
        deadline = time.monotonic() + timeout
        while self._repair_queue.unfinished_tasks:
            if time.monotonic() >= deadline:
                return False
            time.sleep(0.005)
        return True

    def reset_metrics(self, *, latency: bool = True) -> None:
        """Start a fresh measurement window without changing stored data."""

        with self._lock:
            for name in self._counters:
                self._counters[name] = 0
            if latency:
                self._latency = LatencyRecorder()

    def stats(self) -> dict[str, object]:
        with self._lock:
            counters = dict(self._counters)
            tables = []
            for reader in self._readers:
                tables.append(
                    {
                        "table_id": reader.table_id,
                        "records": reader.record_count,
                        "blocks": reader.block_count,
                        "summary_status": reader.summary_status,
                        "summary_copy": (
                            reader.summary.source_copy
                            if reader.summary is not None
                            else None
                        ),
                        "summary_error": reader.summary_error,
                        "reader_stats": dict(reader.stats.__dict__),
                    }
                )
            reports = list(self._repair_reports)
            latency = self._latency.snapshot()
        existing_by_summary = (
            counters["existing_summary_hits"]
            + counters["existing_healthy_fallback_hits"]
        )
        healthy_summary_hit_rate = (
            counters["existing_summary_hits"] / existing_by_summary
            if existing_by_summary
            else 0.0
        )
        positive_rate = (
            counters["existing_summary_positive"]
            / counters["existing_summary_hits"]
            if counters["existing_summary_hits"]
            else 0.0
        )
        return {
            "counters": counters,
            "latency": latency,
            "healthy_summary_hit_rate": healthy_summary_hit_rate,
            "existing_summary_positive_rate": positive_rate,
            "healthy_summary_queries": existing_by_summary,
            "summary_route_rate": counters["summary_queries"]
            / max(1, counters["lookups"]),
            "read_memory": {
                "limit_bytes": self._budget.limit_bytes,
                "inflight_bytes": self._budget.current_bytes,
                "peak_bytes": self._budget.peak_bytes,
                "total_read_bytes": self._budget.total_read_bytes,
            },
            "tables": tables,
            "repair_reports": reports,
        }

    def close(self) -> None:
        with self._lock:
            if self._closing:
                return
            self._closing = True
        thread = self._repair_thread
        if thread is not None:
            self._repair_queue.put(None)
            thread.join(timeout=10.0)
        for reader in self._readers:
            reader.close()
        if self._wal is not None:
            self._wal.close()

    def __enter__(self) -> "LSMEngine":
        return self

    def __exit__(self, *_exc_info: object) -> None:
        self.close()
