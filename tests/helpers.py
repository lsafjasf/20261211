"""Shared block factories for the test-suite."""

from __future__ import annotations

import random

from verifier import make_block
from verifier.blocks import EncodedBlock


def build_streams(num_streams: int, blocks_per_stream: int, payload_size: int = 64):
    """Deterministically build {stream_id: [blocks in sequence order]}."""
    rng = random.Random(20261211)
    streams: dict[str, list] = {}
    for s in range(num_streams):
        stream_id = f"stream-{s:03d}"
        blocks = []
        for i in range(blocks_per_stream):
            payload = rng.randbytes(payload_size)
            blocks.append(make_block(stream_id, f"{stream_id}-blk-{i:06d}", i, payload))
        streams[stream_id] = blocks
    return streams


def flatten(streams) -> list:
    return [block for blocks in streams.values() for block in blocks]


def corrupt_payload(block: EncodedBlock) -> EncodedBlock:
    """Same identity, tampered payload (integrity fields no longer match)."""
    return EncodedBlock(
        stream_id=block.stream_id,
        block_id=block.block_id,
        sequence=block.sequence,
        payload=block.payload + b"x",
        crc32=block.crc32,
        sha256=block.sha256,
    )
