"""Binary encoding helpers shared by data blocks and index pages."""

from __future__ import annotations

import struct
import zlib

UINT16 = struct.Struct(">H")
UINT32 = struct.Struct(">I")
UINT64 = struct.Struct(">Q")

# Every on-disk page/block starts with this 4-byte marker.
MAGIC = b"SIDX"
# Current on-disk format version.
VERSION = 1

# Size of the fixed header on every data block:
# magic(4) version(1) flags(1) record_count(4) payload_len(4)
# first_key_len(2) first_key(v) prev_crc(4) crc32(4)
BLOCK_FIXED_SIZE = 4 + 1 + 1 + 4 + 4 + 2 + 4 + 4

# Size of the fixed header on every index page:
# magic(4) version(1) level(1) entry_count(4) payload_len(4) crc32(4)
PAGE_FIXED_SIZE = 4 + 1 + 1 + 4 + 4 + 4

# Index file trailer:
# magic(4) version(1) root_page(4) page_count(4) leaf_count(4)
# entry_count(8) fanout(4) page_size(4) meta_crc(4) crc32(4)
TRAILER_SIZE = 4 + 1 + 4 + 4 + 4 + 8 + 4 + 4 + 4 + 4


def crc32(data: bytes, value: int = 0) -> int:
    """CRC32 returned as an unsigned 32-bit integer."""
    return zlib.crc32(data, value) & 0xFFFFFFFF


def pack_u16(value: int) -> bytes:
    return UINT16.pack(value)


def unpack_u16(buf: bytes, offset: int = 0) -> int:
    return UINT16.unpack_from(buf, offset)[0]


def pack_u32(value: int) -> bytes:
    return UINT32.pack(value)


def unpack_u32(buf: bytes, offset: int = 0) -> int:
    return UINT32.unpack_from(buf, offset)[0]


def pack_u64(value: int) -> bytes:
    return UINT64.pack(value)


def unpack_u64(buf: bytes, offset: int = 0) -> int:
    return UINT64.unpack_from(buf, offset)[0]


def encode_key(key: bytes) -> bytes:
    """Length-prefixed key (u16 length + raw bytes)."""
    if len(key) > 0xFFFF:
        raise ValueError("key exceeds 65535 bytes")
    return pack_u16(len(key)) + key


def decode_key(buf: bytes, offset: int) -> tuple[bytes, int]:
    length = unpack_u16(buf, offset)
    offset += 2
    key = buf[offset : offset + length]
    return key, offset + length
