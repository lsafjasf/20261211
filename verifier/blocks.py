"""Encoded block model."""

from __future__ import annotations

import hashlib
import zlib
from dataclasses import dataclass
from enum import Enum


class BlockStatus(Enum):
    """Stable classification labels for a submitted block."""

    OK = "ok"
    DUPLICATE = "duplicate"
    MISSING = "missing"
    CORRUPT = "corrupt"
    ERROR = "error"  # internal failure, isolated to this item


@dataclass(frozen=True, slots=True)
class EncodedBlock:
    """One encoded block travelling on a stream.

    ``sequence`` is the producer-side position inside ``stream_id`` and is
    what allows the joint verifier to canonicalize arrival order.
    """

    stream_id: str
    block_id: str
    sequence: int
    payload: bytes
    crc32: int
    sha256: str


def make_block(stream_id: str, block_id: str, sequence: int, payload: bytes) -> EncodedBlock:
    """Encode a payload into a block, computing its integrity fields."""
    return EncodedBlock(
        stream_id=stream_id,
        block_id=block_id,
        sequence=sequence,
        payload=payload,
        crc32=zlib.crc32(payload) & 0xFFFFFFFF,
        sha256=hashlib.sha256(payload).hexdigest(),
    )
