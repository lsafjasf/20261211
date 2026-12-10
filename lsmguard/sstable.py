"""Immutable, fixed-block SSTables with crash-safe summary sidecars."""

from __future__ import annotations

import bisect
import os
import struct
import tempfile
import threading
from dataclasses import dataclass
from pathlib import Path
from typing import Callable, Iterable

from .budget import ReadBudget
from .codec import Record, crc32, decode_records, encode_records
from .errors import (
    BudgetExceededError,
    DataCorruptionError,
    SummaryCorruptionError,
)
from .summary import (
    SummaryBuilder,
    SummarySnapshot,
    load_summary,
)

SST_MAGIC = b"LSMGST03"
SST_VERSION = 3
BLOCK_MAGIC = b"BLK3"
DATA_OFFSET = 64
DEFAULT_BLOCK_SIZE = 64 * 1024

SST_HEADER = struct.Struct("<8sIIQQIIQQI")
BLOCK_HEADER = struct.Struct("<4sIIIIII")
BLOCK_META_PREFIX = struct.Struct("<4sIIIII")
U32 = struct.Struct("<I")
SUMMARY_TARGET_RATIO = 0.12


def summary_path_for(data_path: Path) -> Path:
    return data_path.with_suffix(".sum")


def _fsync_directory(path: Path) -> None:
    fd = os.open(path, os.O_RDONLY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def _encode_sst_header(
    *, table_id: int, record_count: int, block_size: int, block_count: int
) -> bytes:
    data_offset = DATA_OFFSET
    file_size = data_offset + block_size * block_count
    body = struct.pack(
        "<8sIIQQIIQQ",
        SST_MAGIC,
        SST_VERSION,
        0,
        table_id,
        record_count,
        block_size,
        block_count,
        data_offset,
        file_size,
    )
    return body + U32.pack(crc32(body)) + b"\0" * (DATA_OFFSET - len(body) - 4)


def _block_meta_crc(
    entry_count: int,
    first_key: bytes,
    last_key: bytes,
    payload_len: int,
    data_crc: int,
) -> int:
    prefix = BLOCK_META_PREFIX.pack(
        BLOCK_MAGIC,
        entry_count,
        len(first_key),
        len(last_key),
        payload_len,
        data_crc,
    )
    return crc32(prefix + first_key + last_key)


def choose_summary_bits(
    requested: int,
    *,
    record_count: int,
    data_bytes: int,
    block_entries: list[int],
    block_key_bytes: list[int],
    target_ratio: float = SUMMARY_TARGET_RATIO,
) -> int:
    """Pick the largest requested filter width that fits the space budget.

    The estimate includes both copies, Bloom headers, sparse-index entries, and
    slot checksums.  It targets 12%, leaving margin below the 15% hard limit.
    """

    requested = max(2, min(32, int(requested)))
    budget = target_ratio * data_bytes
    for bits in range(requested, 1, -1):
        table_bit_count = max(64, record_count * bits)
        table_bit_count = (table_bit_count + 63) // 64 * 64
        table_bloom = 20 + table_bit_count // 8
        block_bloom = 0
        for entries in block_entries:
            bit_count = max(64, entries * bits)
            bit_count = (bit_count + 63) // 64 * 64
            block_bloom += 20 + bit_count // 8
        index = sum(28 + key_bytes for key_bytes in block_key_bytes)
        slot = 64 + table_bloom + block_bloom + index + 4
        summary_file = 68 + 2 * slot
        if summary_file <= budget:
            return bits
    return 2


@dataclass(frozen=True)
class SSTWriteStats:
    table_id: int
    record_count: int
    block_count: int
    bits_per_key: int
    data_bytes: int
    summary_bytes: int

    @property
    def summary_space_ratio(self) -> float:
        return self.summary_bytes / max(1, self.data_bytes)


def write_sstable(
    path: Path,
    records: Iterable[Record],
    *,
    table_id: int,
    block_size: int = DEFAULT_BLOCK_SIZE,
    bits_per_key: int = 8,
    generation: int = 0,
) -> SSTWriteStats:
    """Write one immutable SSTable and both summary copies.

    The data file is finalized first.  If summary publication is interrupted,
    readers can still rebuild it from the authoritative data blocks.
    """

    records = sorted(records, key=lambda record: record.key)
    if not records:
        raise ValueError("cannot write an empty SSTable")
    if block_size < 4096 or block_size > 16 * 1024 * 1024:
        raise ValueError("block size must be between 4 KiB and 16 MiB")
    previous: bytes | None = None
    for record in records:
        if previous is not None and record.key <= previous:
            raise ValueError("SSTable keys must be unique and strictly ordered")
        if not record.key:
            raise ValueError("empty keys are not supported")
        if BLOCK_HEADER.size + 2 * len(record.key) + 4 + record.encoded_size > block_size:
            raise ValueError("record does not fit in an SSTable block")
        previous = record.key

    groups: list[list[Record]] = []
    current: list[Record] = []
    current_entries_bytes = 4
    for record in records:
        first_key = current[0].key if current else record.key
        prospective = current_entries_bytes + record.encoded_size
        overhead = BLOCK_HEADER.size + len(first_key) + len(record.key)
        if current and overhead + prospective > block_size:
            groups.append(current)
            current = []
            current_entries_bytes = 4
        current.append(record)
        current_entries_bytes += record.encoded_size
    if current:
        groups.append(current)

    path.parent.mkdir(parents=True, exist_ok=True)
    fd, temp_name = tempfile.mkstemp(
        prefix=f".{path.name}.", suffix=".tmp", dir=path.parent
    )
    data_bytes = DATA_OFFSET + len(groups) * block_size
    effective_bits = choose_summary_bits(
        bits_per_key,
        record_count=len(records),
        data_bytes=data_bytes,
        block_entries=[len(group) for group in groups],
        block_key_bytes=[len(group[0].key) + len(group[-1].key) for group in groups],
    )
    builder = SummaryBuilder(
        table_id=table_id,
        generation=generation,
        record_count=len(records),
        block_count=len(groups),
        bits_per_key=effective_bits,
    )
    try:
        with os.fdopen(fd, "wb") as stream:
            stream.write(b"\0" * DATA_OFFSET)
            for block_id, group in enumerate(groups):
                first_key = group[0].key
                last_key = group[-1].key
                payload = encode_records(group)
                block_body = first_key + last_key + payload
                data_crc = crc32(block_body)
                meta_crc = _block_meta_crc(
                    len(group),
                    first_key,
                    last_key,
                    len(payload),
                    data_crc,
                )
                header = BLOCK_HEADER.pack(
                    BLOCK_MAGIC,
                    len(group),
                    len(first_key),
                    len(last_key),
                    len(payload),
                    data_crc,
                    meta_crc,
                )
                block_offset = DATA_OFFSET + block_id * block_size
                used = len(header) + len(block_body)
                if used > block_size:
                    raise ValueError("internal block sizing error")
                stream.write(header)
                stream.write(block_body)
                stream.write(b"\0" * (block_size - used))
                builder.add_block(
                    block_id=block_id,
                    first_key=first_key,
                    last_key=last_key,
                    entry_count=len(group),
                    block_offset=block_offset,
                    keys=(record.key for record in group),
                )
            stream.seek(0)
            stream.write(
                _encode_sst_header(
                    table_id=table_id,
                    record_count=len(records),
                    block_size=block_size,
                    block_count=len(groups),
                )
            )
            stream.flush()
            os.fsync(stream.fileno())
        os.replace(temp_name, path)
        _fsync_directory(path.parent)
    except BaseException:
        try:
            os.unlink(temp_name)
        except FileNotFoundError:
            pass
        raise

    summary_bytes = builder.write(summary_path_for(path))
    return SSTWriteStats(
        table_id=table_id,
        record_count=len(records),
        block_count=len(groups),
        bits_per_key=effective_bits,
        data_bytes=os.path.getsize(path),
        summary_bytes=summary_bytes,
    )


@dataclass(frozen=True)
class LookupTrace:
    found: bool
    value: bytes | None
    tombstone: bool
    summary_used: bool
    summary_positive: bool
    source: str


@dataclass
class ReaderStats:
    lookups: int = 0
    summary_lookups: int = 0
    fallback_lookups: int = 0
    summary_positive: int = 0
    found: int = 0
    summary_invalidations: int = 0
    rebuilds: int = 0


class SSTableReader:
    """Point reads over one immutable SSTable."""

    def __init__(
        self,
        path: Path,
        *,
        expected_table_id: int | None = None,
        read_memory_limit: int = 512 * 1024 * 1024,
        budget: ReadBudget | None = None,
    ):
        self.path = Path(path)
        self.summary_path = summary_path_for(self.path)
        self.budget = budget or ReadBudget(read_memory_limit)
        self._fd = os.open(self.path, os.O_RDONLY)
        self._close_lock = threading.Lock()
        self._summary_lock = threading.Lock()
        self._closed = False
        self._summary: SummarySnapshot | None = None
        self._summary_error: str | None = None
        self._summary_bytes_held = 0
        self._first_keys: tuple[bytes, ...] = ()
        self.stats = ReaderStats()
        try:
            self._load_header(expected_table_id)
            self.reload_summary()
        except BaseException:
            os.close(self._fd)
            self._closed = True
            raise

    def _read(self, offset: int, length: int) -> bytes:
        data = self.budget.read(self._fd, offset, length)
        if len(data) != length:
            raise DataCorruptionError(
                f"short read at {offset}: wanted {length}, got {len(data)}"
            )
        return data

    def _load_header(self, expected_table_id: int | None) -> None:
        file_size = self.path.stat().st_size
        if file_size < DATA_OFFSET:
            raise DataCorruptionError("SSTable is shorter than its header")
        raw = self._read(0, SST_HEADER.size)
        (
            magic,
            version,
            flags,
            table_id,
            record_count,
            block_size,
            block_count,
            data_offset,
            stored_file_size,
            header_crc,
        ) = SST_HEADER.unpack(raw)
        if crc32(raw[:-4]) != header_crc:
            raise DataCorruptionError("SSTable header checksum mismatch")
        if magic != SST_MAGIC or version != SST_VERSION or flags != 0:
            raise DataCorruptionError("unsupported SSTable header")
        if expected_table_id is not None and table_id != expected_table_id:
            raise DataCorruptionError("SSTable id does not match its filename")
        if record_count <= 0 or block_count <= 0:
            raise DataCorruptionError("SSTable declares an empty table")
        if not 4096 <= block_size <= 16 * 1024 * 1024:
            raise DataCorruptionError("invalid SSTable block size")
        if data_offset != DATA_OFFSET:
            raise DataCorruptionError("invalid SSTable data offset")
        expected_size = data_offset + block_size * block_count
        if stored_file_size != expected_size or file_size != expected_size:
            raise DataCorruptionError("SSTable file size mismatch")
        self.table_id = table_id
        self.record_count = record_count
        self.block_size = block_size
        self.block_count = block_count
        self.data_offset = data_offset
        self.file_size = file_size

    def _block_offset(self, block_id: int) -> int:
        if not 0 <= block_id < self.block_count:
            raise DataCorruptionError("block id is out of range")
        return self.data_offset + block_id * self.block_size

    def _read_block_meta(self, block_id: int) -> tuple[int, bytes, bytes, int, int]:
        offset = self._block_offset(block_id)
        raw = self._read(offset, BLOCK_HEADER.size)
        (
            magic,
            entry_count,
            first_len,
            last_len,
            payload_len,
            data_crc,
            meta_crc,
        ) = BLOCK_HEADER.unpack(raw)
        if magic != BLOCK_MAGIC:
            raise DataCorruptionError(f"block {block_id} has invalid magic")
        if entry_count <= 0 or entry_count > self.block_size // 9:
            raise DataCorruptionError(f"block {block_id} has invalid entry count")
        if first_len <= 0 or last_len <= 0:
            raise DataCorruptionError(f"block {block_id} has empty boundary keys")
        total = BLOCK_HEADER.size + first_len + last_len + payload_len
        if total > self.block_size:
            raise DataCorruptionError(f"block {block_id} exceeds its slot")
        keys = self._read(offset + BLOCK_HEADER.size, first_len + last_len)
        first_key = keys[:first_len]
        last_key = keys[first_len:]
        expected_meta_crc = _block_meta_crc(
            entry_count, first_key, last_key, payload_len, data_crc
        )
        if expected_meta_crc != meta_crc:
            raise DataCorruptionError(f"block {block_id} metadata checksum mismatch")
        if first_key > last_key:
            raise DataCorruptionError(f"block {block_id} key range is inverted")
        return entry_count, first_key, last_key, payload_len, data_crc

    def _read_block(self, block_id: int) -> list[Record]:
        entry_count, first_key, last_key, payload_len, data_crc = (
            self._read_block_meta(block_id)
        )
        offset = self._block_offset(block_id) + BLOCK_HEADER.size
        keys = self._read(offset, len(first_key) + len(last_key))
        payload = self._read(
            offset + len(first_key) + len(last_key), payload_len
        )
        if crc32(keys + payload) != data_crc:
            raise DataCorruptionError(f"block {block_id} data checksum mismatch")
        records = decode_records(payload, expected_count=entry_count)
        if records[0].key != first_key or records[-1].key != last_key:
            raise DataCorruptionError(f"block {block_id} boundary keys mismatch")
        previous: bytes | None = None
        for record in records:
            if previous is not None and record.key <= previous:
                raise DataCorruptionError(f"block {block_id} is not sorted")
            previous = record.key
        return records

    @staticmethod
    def _find_record(records: list[Record], key: bytes) -> Record | None:
        keys = [record.key for record in records]
        index = bisect.bisect_left(keys, key)
        if index < len(records) and records[index].key == key:
            return records[index]
        return None

    def _summary_lookup(self, key: bytes) -> LookupTrace:
        snapshot = self._summary
        if snapshot is None:
            raise SummaryCorruptionError("summary is unavailable")
        if key < snapshot.blocks[0].first_key or key > snapshot.blocks[-1].last_key:
            return LookupTrace(False, None, False, True, False, "summary_negative")
        table_positive = snapshot.table_bloom.may_contain(key)
        if not table_positive:
            return LookupTrace(False, None, False, True, False, "summary_negative")
        index = bisect.bisect_right(self._first_keys, key) - 1
        if index < 0:
            return LookupTrace(False, None, False, True, False, "summary_negative")
        block = snapshot.blocks[index]
        block_positive = block.bloom.may_contain(key)
        if not block_positive:
            return LookupTrace(False, None, False, True, False, "summary_negative")
        record = self._find_record(self._read_block(block.block_id), key)
        if record is None:
            return LookupTrace(False, None, False, True, True, "summary_positive")
        return LookupTrace(
            True,
            None if record.tombstone else record.value,
            record.tombstone,
            True,
            True,
            "summary",
        )

    def _fallback_candidate(self, key: bytes) -> int | None:
        _count, first_key, _last_key, _payload, _crc = self._read_block_meta(0)
        if key < first_key:
            return None
        low, high = 0, self.block_count - 1
        while low < high:
            middle = (low + high + 1) // 2
            _count, middle_first, _last, _payload, _crc = self._read_block_meta(
                middle
            )
            if middle_first <= key:
                low = middle
            else:
                high = middle - 1
        return low

    def _fallback_lookup(self, key: bytes) -> LookupTrace:
        block_id = self._fallback_candidate(key)
        if block_id is None:
            return LookupTrace(False, None, False, False, False, "fallback_index")
        record = self._find_record(self._read_block(block_id), key)
        if record is None:
            return LookupTrace(False, None, False, False, False, "fallback_index")
        return LookupTrace(
            True,
            None if record.tombstone else record.value,
            record.tombstone,
            False,
            False,
            "fallback_index",
        )

    def point_lookup(self, key: bytes) -> LookupTrace:
        self.stats.lookups += 1
        if self._summary is not None:
            try:
                trace = self._summary_lookup(key)
            except SummaryCorruptionError:
                self._invalidate_summary()
                trace = self._fallback_lookup(key)
                self.stats.fallback_lookups += 1
            else:
                self.stats.summary_lookups += 1
        else:
            trace = self._fallback_lookup(key)
            self.stats.fallback_lookups += 1
        if trace.summary_positive:
            self.stats.summary_positive += 1
        if trace.found:
            self.stats.found += 1
        return trace

    def lookup(self, key: bytes) -> bytes | None:
        trace = self.point_lookup(key)
        return trace.value if trace.found and not trace.tombstone else None

    def _invalidate_summary(self) -> None:
        with self._summary_lock:
            held = self._summary_bytes_held
            self._summary = None
            self._first_keys = ()
            self._summary_bytes_held = 0
            self._summary_error = "summary was invalidated during lookup"
            self.stats.summary_invalidations += 1
        if held:
            self.budget.release(held)

    def reload_summary(self) -> bool:
        """Reload a validated summary copy; keep the old copy on failure."""

        try:
            snapshot = load_summary(
                self.summary_path,
                expected_table_id=self.table_id,
                expected_records=self.record_count,
                expected_blocks=self.block_count,
                data_offset=self.data_offset,
                block_size=self.block_size,
                max_bytes=self.budget.limit_bytes,
                budget=self.budget,
            )
            self.budget.hold(snapshot.encoded_bytes)
        except (SummaryCorruptionError, BudgetExceededError) as exc:
            with self._summary_lock:
                self._summary_error = str(exc)
            return False
        with self._summary_lock:
            old_held = self._summary_bytes_held
            self._summary = snapshot
            self._first_keys = tuple(block.first_key for block in snapshot.blocks)
            self._summary_bytes_held = snapshot.encoded_bytes
            self._summary_error = None
        if old_held:
            self.budget.release(old_held)
        return True

    def rebuild_summary(
        self, *, on_block: Callable[[], None] | None = None
    ) -> int:
        """Stream blocks, rebuild both summary copies, and publish atomically."""

        block_entries: list[int] = []
        block_key_bytes: list[int] = []
        for block_id in range(self.block_count):
            entry_count, first_key, last_key, _payload, _crc = self._read_block_meta(
                block_id
            )
            block_entries.append(entry_count)
            block_key_bytes.append(len(first_key) + len(last_key))
            if on_block is not None:
                on_block()
        bits_per_key = choose_summary_bits(
            8,
            record_count=self.record_count,
            data_bytes=self.file_size,
            block_entries=block_entries,
            block_key_bytes=block_key_bytes,
        )
        generation = (
            self._summary.generation + 1
            if self._summary is not None
            else 1
        )
        builder = SummaryBuilder(
            table_id=self.table_id,
            generation=generation,
            record_count=self.record_count,
            block_count=self.block_count,
            bits_per_key=bits_per_key,
        )
        for block_id in range(self.block_count):
            records = self._read_block(block_id)
            builder.add_block(
                block_id=block_id,
                first_key=records[0].key,
                last_key=records[-1].key,
                entry_count=len(records),
                block_offset=self._block_offset(block_id),
                keys=(record.key for record in records),
            )
            if on_block is not None:
                on_block()
        summary_bytes = builder.write(self.summary_path)
        if not self.reload_summary():
            raise SummaryCorruptionError(
                f"rebuilt summary failed validation: {self._summary_error}"
            )
        self.stats.rebuilds += 1
        return summary_bytes

    @property
    def summary(self) -> SummarySnapshot | None:
        return self._summary

    @property
    def summary_error(self) -> str | None:
        return self._summary_error

    @property
    def summary_needs_repair(self) -> bool:
        return self._summary is None or self._summary.source_copy != "A"

    @property
    def summary_status(self) -> str:
        if self._summary is None:
            return "unavailable"
        if self._summary.source_copy != "A":
            return "degraded"
        return "healthy"

    def close(self) -> None:
        with self._close_lock:
            if self._closed:
                return
            self._closed = True
            held = self._summary_bytes_held
            self._summary = None
            self._summary_bytes_held = 0
            if held:
                self.budget.release(held)
            os.close(self._fd)

    def __enter__(self) -> "SSTableReader":
        return self

    def __exit__(self, *_exc_info: object) -> None:
        self.close()
