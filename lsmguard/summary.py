"""Checksummed, dual-copy summary metadata for one SSTable."""

from __future__ import annotations

import os
import struct
import tempfile
from dataclasses import dataclass
from pathlib import Path
from typing import Iterable

from .bloom import BloomAccumulator, BloomFilter
from .budget import ReadBudget
from .codec import crc32
from .errors import BudgetExceededError, SummaryCorruptionError

SUMMARY_MAGIC = b"LSMSUMF2"
SLOT_MAGIC = b"LSMSUM02"
SUMMARY_VERSION = 2

FILE_HEADER = struct.Struct("<8sIIQQQIQQII")
SLOT_HEADER = struct.Struct("<8sIIQQQIIIIQ")
INDEX_ENTRY = struct.Struct("<IIQIII")
U32 = struct.Struct("<I")

FLAG_COPY_A = 1
FLAG_COPY_B = 2


@dataclass(frozen=True)
class BlockSummary:
    block_id: int
    first_key: bytes
    last_key: bytes
    entry_count: int
    block_offset: int
    bloom: BloomFilter


@dataclass(frozen=True)
class SummarySnapshot:
    table_id: int
    generation: int
    record_count: int
    block_count: int
    bits_per_key: int
    table_bloom: BloomFilter
    blocks: tuple[BlockSummary, ...]
    source_copy: str
    encoded_bytes: int


def _header_bytes(
    flags: int,
    generation: int,
    a_off: int,
    a_len: int,
    a_crc: int,
    b_off: int,
    b_len: int,
    b_crc: int,
) -> bytes:
    body = struct.pack(
        "<8sIIQQQIQQI",
        SUMMARY_MAGIC,
        SUMMARY_VERSION,
        flags,
        generation,
        a_off,
        a_len,
        a_crc,
        b_off,
        b_len,
        b_crc,
    )
    return body + U32.pack(crc32(body))


def _read_exact(
    fd: int, offset: int, length: int, budget: ReadBudget | None = None
) -> bytes:
    if length < 0:
        raise SummaryCorruptionError("negative read length")
    data = budget.read(fd, offset, length) if budget is not None else os.pread(
        fd, length, offset
    )
    if len(data) != length:
        raise SummaryCorruptionError("truncated summary file")
    return data


def _parse_slot(
    raw: bytes,
    *,
    expected_table_id: int,
    expected_generation: int,
    expected_records: int,
    expected_blocks: int,
    data_offset: int,
    block_size: int,
    source_copy: str,
) -> SummarySnapshot:
    if len(raw) < SLOT_HEADER.size + U32.size:
        raise SummaryCorruptionError("summary slot is too short")
    body, stored_crc = raw[:-4], U32.unpack_from(raw, len(raw) - 4)[0]
    if crc32(body) != stored_crc:
        raise SummaryCorruptionError("summary slot checksum mismatch")

    (
        magic,
        version,
        flags,
        table_id,
        generation,
        record_count,
        block_count,
        bits_per_key,
        table_bloom_len,
        index_len,
        _reserved,
    ) = SLOT_HEADER.unpack_from(raw, 0)
    if magic != SLOT_MAGIC or version != SUMMARY_VERSION:
        raise SummaryCorruptionError("unsupported summary slot")
    if flags != 0:
        raise SummaryCorruptionError("unknown summary slot flags")
    if table_id != expected_table_id or generation != expected_generation:
        raise SummaryCorruptionError("summary generation or table id mismatch")
    if record_count != expected_records or block_count != expected_blocks:
        raise SummaryCorruptionError("summary counts do not match SSTable header")
    if not 2 <= bits_per_key <= 32:
        raise SummaryCorruptionError("invalid bits-per-key")

    cursor = SLOT_HEADER.size
    if table_bloom_len <= 0 or table_bloom_len > len(body) - cursor:
        raise SummaryCorruptionError("invalid table Bloom length")
    table_bloom = BloomFilter.from_bytes(
        raw[cursor : cursor + table_bloom_len]
    )
    cursor += table_bloom_len
    if index_len <= 0 or index_len > len(body) - cursor:
        raise SummaryCorruptionError("invalid summary index length")
    index_end = cursor + index_len
    bloom_cursor = index_end
    blocks: list[BlockSummary] = []
    previous_key: bytes | None = None
    counted_records = 0
    for expected_id in range(block_count):
        if cursor + INDEX_ENTRY.size > index_end:
            raise SummaryCorruptionError("truncated summary index entry")
        first_len, last_len, block_offset, entry_count, bloom_len, block_id = (
            INDEX_ENTRY.unpack_from(raw, cursor)
        )
        cursor += INDEX_ENTRY.size
        key_bytes = first_len + last_len
        if cursor + key_bytes > index_end:
            raise SummaryCorruptionError("summary index key exceeds section")
        first_key = raw[cursor : cursor + first_len]
        cursor += first_len
        last_key = raw[cursor : cursor + last_len]
        cursor += last_len
        if block_id != expected_id:
            raise SummaryCorruptionError("summary block order mismatch")
        if block_offset != data_offset + expected_id * block_size:
            raise SummaryCorruptionError("summary block offset mismatch")
        if entry_count <= 0:
            raise SummaryCorruptionError("empty block in summary")
        if previous_key is not None and first_key <= previous_key:
            raise SummaryCorruptionError("summary keys are not strictly ordered")
        if first_key > last_key:
            raise SummaryCorruptionError("summary block key range is inverted")
        if bloom_len <= 0 or bloom_cursor + bloom_len > len(body):
            raise SummaryCorruptionError("invalid block Bloom length")
        bloom = BloomFilter.from_bytes(raw[bloom_cursor : bloom_cursor + bloom_len])
        bloom_cursor += bloom_len
        blocks.append(
            BlockSummary(
                block_id,
                first_key,
                last_key,
                entry_count,
                block_offset,
                bloom,
            )
        )
        previous_key = last_key
        counted_records += entry_count
    if cursor != index_end:
        raise SummaryCorruptionError("summary index has trailing bytes")
    if bloom_cursor != len(body):
        raise SummaryCorruptionError("summary Bloom section has trailing bytes")
    if counted_records != record_count:
        raise SummaryCorruptionError("summary block counts do not sum to records")
    return SummarySnapshot(
        table_id=table_id,
        generation=generation,
        record_count=record_count,
        block_count=block_count,
        bits_per_key=bits_per_key,
        table_bloom=table_bloom,
        blocks=tuple(blocks),
        source_copy=source_copy,
        encoded_bytes=len(raw),
    )


def load_summary(
    path: Path,
    *,
    expected_table_id: int,
    expected_records: int,
    expected_blocks: int,
    data_offset: int,
    block_size: int,
    max_bytes: int,
    budget: ReadBudget | None = None,
) -> SummarySnapshot:
    """Load one valid copy, or raise ``SummaryCorruptionError``.

    Only one full copy is read at a time.  This bounds resident read memory to
    the largest summary slot, independent of the SSTable's data size.
    """

    try:
        file_size = path.stat().st_size
    except FileNotFoundError as exc:
        raise SummaryCorruptionError("summary file is missing") from exc
    if file_size < FILE_HEADER.size:
        raise SummaryCorruptionError("summary file is truncated")
    if file_size > max_bytes:
        raise BudgetExceededError(
            f"summary file {file_size} exceeds read budget {max_bytes}"
        )
    fd = os.open(path, os.O_RDONLY)
    try:
        header = _read_exact(fd, 0, FILE_HEADER.size, budget)
        (
            magic,
            version,
            flags,
            generation,
            a_off,
            a_len,
            a_crc,
            b_off,
            b_len,
            b_crc,
            header_crc,
        ) = FILE_HEADER.unpack(header)
        if crc32(header[:-4]) != header_crc:
            raise SummaryCorruptionError("summary file header checksum mismatch")
        if magic != SUMMARY_MAGIC or version != SUMMARY_VERSION:
            raise SummaryCorruptionError("unsupported summary file")

        candidates: list[tuple[str, int, int, int]] = []
        if flags & FLAG_COPY_A:
            candidates.append(("A", a_off, a_len, a_crc))
        if flags & FLAG_COPY_B:
            candidates.append(("B", b_off, b_len, b_crc))
        if not candidates:
            raise SummaryCorruptionError("summary file declares no valid copy")

        failure: Exception | None = None
        for copy_name, offset, length, expected_crc in candidates:
            if length <= 0 or length > max_bytes:
                failure = SummaryCorruptionError(f"copy {copy_name} has invalid size")
                continue
            if offset < FILE_HEADER.size or offset + length > file_size:
                failure = SummaryCorruptionError(f"copy {copy_name} is out of bounds")
                continue
            raw = _read_exact(fd, offset, length, budget)
            if crc32(raw) != expected_crc:
                failure = SummaryCorruptionError(f"copy {copy_name} checksum mismatch")
                continue
            try:
                return _parse_slot(
                    raw,
                    expected_table_id=expected_table_id,
                    expected_generation=generation,
                    expected_records=expected_records,
                    expected_blocks=expected_blocks,
                    data_offset=data_offset,
                    block_size=block_size,
                    source_copy=copy_name,
                )
            except SummaryCorruptionError as exc:
                failure = exc
        if failure is not None:
            raise failure
        raise SummaryCorruptionError("no readable summary copy")
    finally:
        os.close(fd)


class SummaryBuilder:
    """Build both summary copies while streaming SSTable blocks."""

    def __init__(
        self,
        *,
        table_id: int,
        generation: int,
        record_count: int,
        block_count: int,
        bits_per_key: int = 8,
    ):
        self.table_id = table_id
        self.generation = generation
        self.record_count = record_count
        self.block_count = block_count
        self.bits_per_key = bits_per_key
        self._table_bloom = BloomAccumulator(record_count, bits_per_key)
        self._blocks: list[BlockSummary] = []
        self._previous_key: bytes | None = None

    def add_block(
        self,
        *,
        block_id: int,
        first_key: bytes,
        last_key: bytes,
        entry_count: int,
        block_offset: int,
        keys: Iterable[bytes],
    ) -> None:
        if block_id != len(self._blocks):
            raise ValueError("summary blocks must be added in order")
        keys = list(keys)
        if len(keys) != entry_count or not keys:
            raise ValueError("block key count does not match entry count")
        if first_key != keys[0] or last_key != keys[-1]:
            raise ValueError("block key range is inconsistent")
        if self._previous_key is not None and first_key <= self._previous_key:
            raise ValueError("SSTable keys are not globally ordered")
        bloom = BloomFilter.build(keys, self.bits_per_key)
        for key in keys:
            self._table_bloom.add(key)
        self._blocks.append(
            BlockSummary(
                block_id=block_id,
                first_key=first_key,
                last_key=last_key,
                entry_count=entry_count,
                block_offset=block_offset,
                bloom=bloom,
            )
        )
        self._previous_key = last_key

    def _slot_bytes(self) -> bytes:
        if len(self._blocks) != self.block_count:
            raise ValueError("not all SSTable blocks were added to the summary")
        table_bloom = self._table_bloom.finish().to_bytes()
        index_parts: list[bytes] = []
        bloom_parts: list[bytes] = []
        counted = 0
        for block in self._blocks:
            encoded_bloom = block.bloom.to_bytes()
            index_parts.append(
                INDEX_ENTRY.pack(
                    len(block.first_key),
                    len(block.last_key),
                    block.block_offset,
                    block.entry_count,
                    len(encoded_bloom),
                    block.block_id,
                )
            )
            index_parts.append(block.first_key)
            index_parts.append(block.last_key)
            bloom_parts.append(encoded_bloom)
            counted += block.entry_count
        if counted != self.record_count:
            raise ValueError("summary record count does not match")
        index = b"".join(index_parts)
        blooms = b"".join(bloom_parts)
        header = SLOT_HEADER.pack(
            SLOT_MAGIC,
            SUMMARY_VERSION,
            0,
            self.table_id,
            self.generation,
            self.record_count,
            self.block_count,
            self.bits_per_key,
            len(table_bloom),
            len(index),
            0,
        )
        body = header + table_bloom + index + blooms
        return body + U32.pack(crc32(body))

    def write(self, path: Path) -> int:
        path.parent.mkdir(parents=True, exist_ok=True)
        slot = self._slot_bytes()
        a_off = FILE_HEADER.size
        b_off = a_off + len(slot)
        file_header = _header_bytes(
            FLAG_COPY_A | FLAG_COPY_B,
            self.generation,
            a_off,
            len(slot),
            crc32(slot),
            b_off,
            len(slot),
            crc32(slot),
        )
        fd, temp_name = tempfile.mkstemp(
            prefix=f".{path.name}.", suffix=".tmp", dir=path.parent
        )
        try:
            with os.fdopen(fd, "wb") as stream:
                stream.write(file_header)
                stream.write(slot)
                stream.write(slot)
                stream.flush()
                os.fsync(stream.fileno())
            os.replace(temp_name, path)
            dir_fd = os.open(path.parent, os.O_RDONLY)
            try:
                os.fsync(dir_fd)
            finally:
                os.close(dir_fd)
        except BaseException:
            try:
                os.unlink(temp_name)
            except FileNotFoundError:
                pass
            raise
        return FILE_HEADER.size + 2 * len(slot)
