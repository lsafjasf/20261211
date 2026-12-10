"""File-backed data store with per-block CRC32 checksums.

Layout on disk:

* ``<path>.data`` — raw bytes, appended in block-aligned units
* ``<path>.idx``  — binary index: header, extent records, checksum table

Only the extent map and checksum table live in memory; payload bytes are
always accessed via ``os.pread``/``os.pwrite`` so RSS stays flat
regardless of file size.
"""

import os
import struct
import zlib
from typing import List, Tuple

from .layout import DATA, HOLE, Extent

BLOCK = 4096  # checksum/localization granularity
MAGIC = b"SPLX"
VERSION = 1
_HEADER = struct.Struct("<4sIQQI")  # magic, version, logical size, data size, n_extents
_EXTENT = struct.Struct("<QQBQ")  # start, end, kind, data_off


def _round_up(n: int, unit: int) -> int:
    return (n + unit - 1) // unit * unit


class DataStore:
    """Append-only payload file plus its block checksum table."""

    def __init__(self, data_path: str, fd: int, size: int, checksums: List[int]):
        self.data_path = data_path
        self.fd = fd
        self.size = size  # bytes ever appended (block-aligned)
        self.checksums = checksums  # crc32 per BLOCK of the data file

    # -- lifecycle -------------------------------------------------------

    @classmethod
    def create(cls, data_path: str) -> "DataStore":
        fd = os.open(data_path, os.O_RDWR | os.O_CREAT | os.O_TRUNC, 0o644)
        return cls(data_path, fd, 0, [])

    @classmethod
    def open(cls, data_path: str, size: int, checksums: List[int]) -> "DataStore":
        fd = os.open(data_path, os.O_RDWR)
        return cls(data_path, fd, size, checksums)

    def close(self) -> None:
        if self.fd is not None:
            os.close(self.fd)
            self.fd = None

    # -- io --------------------------------------------------------------

    def _set_crc(self, block_index: int, block: bytes) -> None:
        while len(self.checksums) <= block_index:
            self.checksums.append(0)
        self.checksums[block_index] = zlib.crc32(block) & 0xFFFFFFFF

    def write_stream(self, chunks) -> int:
        """Append ``chunks`` as one block-aligned region; return its offset.

        CRCs are computed per 4 KiB block straight from the source
        buffers (memoryview, no copies); only sub-block seams between
        chunks are staged, and full blocks are written with one pwrite
        per chunk.
        """
        off = _round_up(self.size, BLOCK)
        if off > self.size:  # pad the tail of the previous block
            os.pwrite(self.fd, b"\x00" * (off - self.size), self.size)
        pos = off
        carry = b""
        for chunk in chunks:
            mv = memoryview(chunk)
            if carry:
                need = BLOCK - len(carry)
                carry = carry + bytes(mv[:need])
                mv = mv[need:]
                if len(carry) < BLOCK:
                    continue
                self._set_crc(pos // BLOCK, carry)
                os.pwrite(self.fd, carry, pos)
                pos += BLOCK
                carry = b""
            nfull = len(mv) // BLOCK * BLOCK
            body = mv[:nfull]
            for b in range(0, nfull, BLOCK):
                self._set_crc((pos + b) // BLOCK, body[b : b + BLOCK])
            if nfull:
                os.pwrite(self.fd, body, pos)
                pos += nfull
            carry = bytes(mv[nfull:])
        if carry:
            block = carry + b"\x00" * (BLOCK - len(carry))
            self._set_crc(pos // BLOCK, block)
            os.pwrite(self.fd, block, pos)
            pos += BLOCK
        self.size = pos
        return off

    def append(self, data: bytes) -> int:
        """Append ``data`` at a block-aligned offset; returns that offset."""
        return self.write_stream([data])

    def read(self, off: int, length: int) -> bytes:
        return os.pread(self.fd, length, off)

    def verify_blocks(self, first_block: int, nblocks: int) -> List[int]:
        """Return the indices of blocks whose CRC does not match."""
        bad = []
        for b in range(first_block, first_block + nblocks):
            chunk = os.pread(self.fd, BLOCK, b * BLOCK)
            if len(chunk) < BLOCK:
                chunk = chunk + b"\x00" * (BLOCK - len(chunk))
            if (zlib.crc32(chunk) & 0xFFFFFFFF) != self.checksums[b]:
                bad.append(b)
        return bad

    def fsync(self) -> None:
        os.fsync(self.fd)


# -- index persistence -----------------------------------------------------


def write_index(idx_path: str, size: int, extents: List[Extent], store: DataStore) -> None:
    """Persist layout + checksums atomically (tmp file + rename)."""
    tmp = idx_path + ".tmp"
    with open(tmp, "wb") as f:
        f.write(_HEADER.pack(MAGIC, VERSION, size, store.size, len(extents)))
        for e in extents:
            f.write(_EXTENT.pack(e.start, e.end, e.kind, e.data_off))
        f.write(struct.pack("<I", len(store.checksums)))
        f.write(struct.pack("<%dI" % len(store.checksums), *store.checksums))
        f.flush()
        os.fsync(f.fileno())
    os.replace(tmp, idx_path)


def read_index(idx_path: str) -> Tuple[int, List[Extent], int, List[int]]:
    """Load index; returns (logical size, extents, data size, checksums)."""
    with open(idx_path, "rb") as f:
        raw = f.read()
    magic, version, size, data_size, n_extents = _HEADER.unpack_from(raw, 0)
    if magic != MAGIC or version != VERSION:
        raise ValueError("bad index header")
    off = _HEADER.size
    extents = [
        Extent(*rec)
        for rec in _EXTENT.iter_unpack(raw[off : off + n_extents * _EXTENT.size])
    ]
    off += n_extents * _EXTENT.size
    (n_blocks,) = struct.unpack_from("<I", raw, off)
    off += 4
    checksums = list(struct.unpack_from("<%dI" % n_blocks, raw, off))
    return size, extents, data_size, checksums
