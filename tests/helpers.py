"""Shared fixtures and corruption helpers for the test suite."""

from __future__ import annotations

import os
import tempfile

from sparse_index import build
from sparse_index import codec
from sparse_index.datafile import encode_block


def make_records(count: int) -> list[tuple[bytes, bytes]]:
    return [
        (f"key{i:08d}".encode(), f"value{i:08d}".encode())
        for i in range(count)
    ]


class Dataset:
    def __init__(self, count: int, records_per_block: int = 64) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.dir = self.tmp.name
        self.data_path = os.path.join(self.dir, "data.bin")
        self.index_path = os.path.join(self.dir, "index.bin")
        self.records = make_records(count)
        self.records_per_block = records_per_block
        build(
            self.records,
            self.data_path,
            self.index_path,
            records_per_block=records_per_block,
        )

    def block_offset(self, block_id: int) -> int:
        from sparse_index import load_index

        index = load_index(self.index_path)
        for page in index.pages:
            if page.level != 0:
                continue
            for entry in page.leaf_entries:
                if entry.block_id == block_id:
                    return entry.offset
        raise LookupError(block_id)

    def block_range(self, block_id: int) -> range:
        start = block_id * self.records_per_block
        end = min(start + self.records_per_block, len(self.records))
        return range(start, end)

    def rewrite_block(self, block_id: int, new_records: list[tuple[bytes, bytes]]) -> None:
        offset = self.block_offset(block_id)
        frame = _encode_unchecked(tuple(new_records), block_id)
        with open(self.data_path, "r+b") as handle:
            raw = bytearray(handle.read())
        if len(frame) != self._frame_length(offset, raw):
            raise AssertionError("rewritten frame must keep the same length")
        raw[offset : offset + len(frame)] = frame
        with open(self.data_path, "wb") as handle:
            handle.write(raw)

    @staticmethod
    def _frame_length(offset: int, raw: bytes) -> int:
        from sparse_index.codec import decode_key, unpack_u32

        _, header_end = decode_key(bytes(raw), offset + 14)
        payload_len = unpack_u32(bytes(raw), offset + 10)
        return (header_end - offset) + 4 + payload_len + 4

    def flip_byte(self, offset: int) -> None:
        with open(self.data_path, "r+b") as handle:
            raw = bytearray(handle.read())
        raw[offset] ^= 0xFF
        with open(self.data_path, "wb") as handle:
            handle.write(raw)

    def truncate_tail(self, byte_count: int) -> None:
        size = os.path.getsize(self.data_path)
        with open(self.data_path, "r+b") as handle:
            handle.truncate(size - byte_count)

    def close(self) -> None:
        self.tmp.cleanup()


def _encode_unchecked(
    records: tuple[tuple[bytes, bytes], ...], block_id: int
) -> bytes:
    """Encode a frame without the writer-side monotonicity guard.

    Used to simulate on-disk corruption whose CRC is internally consistent
    but whose payload ordering violates the reader's monotonicity check.
    """
    first_key = records[0][0]
    payload = bytearray()
    payload += codec.pack_u32(len(records))
    for key, value in records:
        payload += codec.encode_key(key)
        payload += codec.pack_u32(len(value))
        payload += value
    header = bytearray()
    header += codec.MAGIC
    header += bytes([codec.VERSION, 0])
    header += codec.pack_u32(len(records))
    header += codec.pack_u32(len(payload))
    header += codec.encode_key(first_key)
    header += codec.pack_u32(0)
    frame_crc = codec.crc32(bytes(header) + bytes(payload))
    return bytes(header) + bytes(payload) + codec.pack_u32(frame_crc)
