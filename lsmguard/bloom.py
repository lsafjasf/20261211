"""Compact, deterministic Bloom filters used by table summaries."""

from __future__ import annotations

import math
import struct
from dataclasses import dataclass

from .errors import SummaryCorruptionError

_MAGIC = b"BLM2"
_HEADER = struct.Struct("<4sIQI")
_MASK64 = (1 << 64) - 1


def _mix64(value: int) -> int:
    value = (value ^ (value >> 30)) * 0xBF58476D1CE4E5B9 & _MASK64
    value = (value ^ (value >> 27)) * 0x94D049BB133111EB & _MASK64
    return value ^ (value >> 31)


def _hashes(key: bytes, seed: int) -> tuple[int, int]:
    # FNV-1a is deterministic across processes, unlike Python's hash().
    h1 = 1469598103934665603
    for byte in key:
        h1 ^= byte
        h1 = h1 * 1099511628211 & _MASK64
    h1 ^= seed & _MASK64
    h1 = _mix64(h1)
    h2 = (_mix64(h1 ^ 0x9E3779B97F4A7C15) | 1) & _MASK64
    return h1, h2


@dataclass(frozen=True)
class BloomFilter:
    """An immutable Bloom filter.

    Bloom filters have false positives but no false negatives.  Persisted
    filters are still protected by summary checksums because a truncated or
    bit-flipped filter can otherwise violate that property.
    """

    bits: bytes
    bit_count: int
    hash_count: int
    seed: int

    @classmethod
    def build(
        cls, keys: list[bytes], bits_per_key: int = 8, seed: int = 0xC0FFEE
    ) -> "BloomFilter":
        bits_per_key = max(2, min(32, int(bits_per_key)))
        bit_count = max(64, len(keys) * bits_per_key)
        bit_count = (bit_count + 63) // 64 * 64
        hash_count = max(1, min(16, round(bits_per_key * math.log(2))))
        raw = bytearray(bit_count // 8)
        for key in keys:
            h1, h2 = _hashes(key, seed)
            for index in range(hash_count):
                bit = (h1 + index * h2) % bit_count
                raw[bit >> 3] |= 1 << (bit & 7)
        return cls(bytes(raw), bit_count, hash_count, seed)

    def may_contain(self, key: bytes) -> bool:
        if not self.bits or self.bit_count <= 0:
            raise SummaryCorruptionError("empty Bloom filter")
        h1, h2 = _hashes(key, self.seed)
        for index in range(self.hash_count):
            bit = (h1 + index * h2) % self.bit_count
            if not self.bits[bit >> 3] & (1 << (bit & 7)):
                return False
        return True

    def to_bytes(self) -> bytes:
        return _HEADER.pack(_MAGIC, self.bit_count, self.hash_count, self.seed) + self.bits

    @classmethod
    def from_bytes(cls, raw: bytes) -> "BloomFilter":
        if len(raw) < _HEADER.size:
            raise SummaryCorruptionError("truncated Bloom filter header")
        magic, bit_count, hash_count, seed = _HEADER.unpack_from(raw, 0)
        if magic != _MAGIC:
            raise SummaryCorruptionError("unexpected Bloom filter magic")
        if bit_count <= 0 or bit_count % 8 or bit_count > (1 << 36):
            raise SummaryCorruptionError("invalid Bloom bit count")
        if not 1 <= hash_count <= 16:
            raise SummaryCorruptionError("invalid Bloom hash count")
        expected = _HEADER.size + bit_count // 8
        if len(raw) != expected:
            raise SummaryCorruptionError(
                f"Bloom length mismatch: expected {expected}, got {len(raw)}"
            )
        return cls(raw[_HEADER.size :], bit_count, hash_count, seed)


class BloomAccumulator:
    """Build a Bloom filter incrementally without retaining all keys."""

    def __init__(self, expected_keys: int, bits_per_key: int = 8, seed: int = 0xC0FFEE):
        bits_per_key = max(2, min(32, int(bits_per_key)))
        bit_count = max(64, max(1, expected_keys) * bits_per_key)
        self.bit_count = (bit_count + 63) // 64 * 64
        self.hash_count = max(1, min(16, round(bits_per_key * math.log(2))))
        self.seed = seed
        self._raw = bytearray(self.bit_count // 8)

    def add(self, key: bytes) -> None:
        h1, h2 = _hashes(key, self.seed)
        for index in range(self.hash_count):
            bit = (h1 + index * h2) % self.bit_count
            self._raw[bit >> 3] |= 1 << (bit & 7)

    def finish(self) -> BloomFilter:
        return BloomFilter(
            bytes(self._raw), self.bit_count, self.hash_count, self.seed
        )
