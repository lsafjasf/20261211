"""Small binary codec helpers."""

from __future__ import annotations

import struct
import zlib
from dataclasses import dataclass
from typing import Iterable

from .errors import DataCorruptionError

U32 = struct.Struct("<I")


def crc32(data: bytes) -> int:
    return zlib.crc32(data) & 0xFFFFFFFF


def checked_u32(raw: bytes, offset: int, limit: int) -> int:
    if offset < 0 or offset + U32.size > limit:
        raise DataCorruptionError("truncated 32-bit field")
    return U32.unpack_from(raw, offset)[0]


def bounded_slice(raw: bytes, start: int, length: int, limit: int) -> bytes:
    if start < 0 or length < 0 or start + length > limit:
        raise DataCorruptionError("field exceeds containing buffer")
    return raw[start : start + length]


@dataclass(frozen=True)
class Record:
    key: bytes
    value: bytes
    tombstone: bool = False

    @property
    def encoded_size(self) -> int:
        return 9 + len(self.key) + len(self.value)


def encode_records(records: Iterable[Record]) -> bytes:
    parts: list[bytes] = []
    count = 0
    for record in records:
        count += 1
        parts.append(
            struct.pack("<IIB", len(record.key), len(record.value), record.tombstone)
        )
        parts.append(record.key)
        parts.append(record.value)
    return struct.pack("<I", count) + b"".join(parts)


def decode_records(payload: bytes, *, expected_count: int | None = None) -> list[Record]:
    if len(payload) < 4:
        raise DataCorruptionError("truncated block record table")
    count = U32.unpack_from(payload, 0)[0]
    if expected_count is not None and count != expected_count:
        raise DataCorruptionError(
            f"block count mismatch: header={expected_count}, payload={count}"
        )
    if count > len(payload) // 9:
        raise DataCorruptionError("impossible record count")
    records: list[Record] = []
    offset = 4
    for _ in range(count):
        if offset + 9 > len(payload):
            raise DataCorruptionError("truncated record header")
        key_len, value_len, flags = struct.unpack_from("<IIB", payload, offset)
        offset += 9
        end = offset + key_len + value_len
        if end > len(payload):
            raise DataCorruptionError("truncated record body")
        key = payload[offset : offset + key_len]
        offset += key_len
        value = payload[offset : offset + value_len]
        offset += value_len
        if flags & ~1:
            raise DataCorruptionError("unknown record flags")
        records.append(Record(key, value, bool(flags & 1)))
    if offset != len(payload):
        raise DataCorruptionError("trailing bytes in block payload")
    return records
