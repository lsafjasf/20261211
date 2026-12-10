"""Sorted key/value data file made of self-describing, checksummed blocks."""

from __future__ import annotations

import os
from dataclasses import dataclass

from .codec import (
    BLOCK_FIXED_SIZE,
    MAGIC,
    VERSION,
    crc32,
    decode_key,
    encode_key,
    pack_u16,
    pack_u32,
    unpack_u16,
    unpack_u32,
)

# Flag bit set on a block whose records are not globally unique
# (reserves wire compatibility; current writer always emits 0).
FLAG_DUPLICATES = 0x01


class DataFormatError(Exception):
    """Raised when on-disk bytes cannot be parsed as a block."""


class ChecksumMismatchError(DataFormatError):
    """Raised when a block's stored CRC does not match its bytes."""


class MonotonicityViolationError(DataFormatError):
    """Raised when keys inside a block are not strictly increasing."""


class TruncatedBlockError(DataFormatError):
    """Raised when the file ends before a block's declared payload does."""


@dataclass(frozen=True)
class Block:
    """One validated data block held in memory."""

    block_id: int
    offset: int
    records: tuple[tuple[bytes, bytes], ...]
    first_key: bytes
    prev_crc: int
    crc: int

    def get(self, key: bytes) -> bytes | None:
        # Blocks are small; binary search keeps lookup logarithmic anyway.
        lo, hi = 0, len(self.records)
        while lo < hi:
            mid = (lo + hi) // 2
            if self.records[mid][0] < key:
                lo = mid + 1
            else:
                hi = mid
        if lo < len(self.records) and self.records[lo][0] == key:
            return self.records[lo][1]
        return None


def encode_block(
    records: tuple[tuple[bytes, bytes], ...],
    offset: int,
    block_id: int,
    prev_crc: int,
) -> bytes:
    """Serialize records into one checksummed block frame."""
    if not records:
        raise ValueError("cannot encode an empty block")
    earlier: bytes | None = None
    for key, _value in records:
        if earlier is not None and key <= earlier:
            raise MonotonicityViolationError(
                f"block {block_id}: records are not strictly ordered"
            )
        earlier = key
    first_key = records[0][0]
    payload = bytearray()
    payload += pack_u32(len(records))
    for key, value in records:
        payload += encode_key(key)
        payload += pack_u32(len(value))
        payload += value

    header = bytearray()
    header += MAGIC
    header += bytes([VERSION, 0])
    header += pack_u32(len(records))
    header += pack_u32(len(payload))
    header += encode_key(first_key)
    header += pack_u32(prev_crc)
    frame_crc = crc32(bytes(header) + bytes(payload))
    return bytes(header) + bytes(payload) + pack_u32(frame_crc)


def decode_block(buf: bytes, offset: int, block_id: int) -> Block:
    """Parse and fully validate one block frame from ``buf`` at ``offset``."""
    if len(buf) - offset < BLOCK_FIXED_SIZE:
        raise TruncatedBlockError(
            f"block {block_id} at offset {offset}: header truncated"
        )
    if buf[offset : offset + 4] != MAGIC:
        raise DataFormatError(
            f"block {block_id} at offset {offset}: bad magic"
        )
    version = buf[offset + 4]
    if version != VERSION:
        raise DataFormatError(
            f"block {block_id}: unsupported version {version}"
        )
    flags = buf[offset + 5]
    record_count = unpack_u32(buf, offset + 6)
    payload_len = unpack_u32(buf, offset + 10)
    first_key, header_end = decode_key(buf, offset + 14)
    prev_crc = unpack_u32(buf, header_end)
    payload_start = header_end + 4
    payload_end = payload_start + payload_len
    crc_end = payload_end + 4
    if crc_end > len(buf):
        raise TruncatedBlockError(
            f"block {block_id} at offset {offset}: payload truncated"
        )

    stored_crc = unpack_u32(buf, payload_end)
    actual_crc = crc32(buf[offset:payload_end])
    if stored_crc != actual_crc:
        raise ChecksumMismatchError(
            f"block {block_id} at offset {offset}: crc mismatch"
        )

    payload = buf[payload_start:payload_end]
    records = _decode_payload(payload, record_count, block_id)
    if records[0][0] != first_key:
        raise DataFormatError(
            f"block {block_id}: header first key does not match payload"
        )
    return Block(
        block_id=block_id,
        offset=offset,
        records=tuple(records),
        first_key=first_key,
        prev_crc=prev_crc,
        crc=stored_crc,
    )


def _decode_payload(
    payload: bytes, record_count: int, block_id: int
) -> list[tuple[bytes, bytes]]:
    pos = 0
    count = unpack_u32(payload, pos)
    pos += 4
    if count != record_count:
        raise DataFormatError(
            f"block {block_id}: record count mismatch {count} != {record_count}"
        )
    records: list[tuple[bytes, bytes]] = []
    previous: bytes | None = None
    for _ in range(count):
        key, pos = decode_key(payload, pos)
        value_len = unpack_u32(payload, pos)
        pos += 4
        value = payload[pos : pos + value_len]
        if len(value) != value_len:
            raise TruncatedBlockError(
                f"block {block_id}: value truncated"
            )
        pos += value_len
        if previous is not None and key <= previous:
            raise MonotonicityViolationError(
                f"block {block_id}: key {key!r} is not greater than "
                f"previous {previous!r}"
            )
        previous = key
        records.append((key, value))
    if pos != len(payload):
        raise DataFormatError(
            f"block {block_id}: {len(payload) - pos} trailing payload bytes"
        )
    return records


class DataFileWriter:
    """Append-only writer that emits fixed-size-record sorted blocks."""

    def __init__(self, path: str, records_per_block: int = 64) -> None:
        self.path = path
        self.records_per_block = records_per_block
        self._file = open(path, "wb")
        self._block_id = 0
        self._prev_crc = 0
        self._offset = 0

    def write_all(self, records: list[tuple[bytes, bytes]]) -> list[tuple[bytes, int, int]]:
        """Write all records and return sparse entries (first_key, offset, block_id)."""
        entries: list[tuple[bytes, int, int]] = []
        cursor = 0
        while cursor < len(records):
            chunk = tuple(
                records[cursor : cursor + self.records_per_block]
            )
            frame = encode_block(chunk, self._offset, self._block_id, self._prev_crc)
            self._file.write(frame)
            entries.append((chunk[0][0], self._offset, self._block_id))
            self._prev_crc = crc32(frame, self._prev_crc)
            self._offset += len(frame)
            self._block_id += 1
            cursor += len(chunk)
        self._file.flush()
        os.fsync(self._file.fileno())
        return entries

    def close(self) -> None:
        self._file.close()

    def __enter__(self) -> "DataFileWriter":
        return self

    def __exit__(self, *exc: object) -> None:
        self.close()
