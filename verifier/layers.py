"""Multi-layer verification chain.

Each layer is an independent, side-effect-free check. The chain runs layers
in order and short-circuits on the first failure. An exception raised inside
any layer is contained and converted into a layer failure for that item only,
so a faulty layer can never corrupt the verification of other items.
"""

from __future__ import annotations

import hashlib
import zlib
from dataclasses import dataclass
from typing import Protocol

from .blocks import EncodedBlock

MAX_PAYLOAD_BYTES = 1 << 20  # 1 MiB per block


@dataclass(frozen=True, slots=True)
class ChainResult:
    passed: bool
    failed_layer: str | None = None
    detail: str = ""


class Layer(Protocol):
    name: str

    def check(self, block: EncodedBlock) -> str | None:
        """Return None when the block passes, else a failure detail."""
        ...


class FormatLayer:
    name = "format"

    def check(self, block: EncodedBlock) -> str | None:
        if not block.stream_id or not block.block_id:
            return "empty stream_id or block_id"
        if block.sequence < 0:
            return "negative sequence"
        if not isinstance(block.payload, (bytes, bytearray)):
            return "payload is not bytes"
        return None


class SizeLayer:
    name = "size"

    def check(self, block: EncodedBlock) -> str | None:
        if len(block.payload) > MAX_PAYLOAD_BYTES:
            return "payload exceeds 1 MiB"
        return None


class ChecksumLayer:
    name = "checksum"

    def check(self, block: EncodedBlock) -> str | None:
        if zlib.crc32(block.payload) & 0xFFFFFFFF != block.crc32:
            return "crc32 mismatch"
        return None


class DigestLayer:
    name = "digest"

    def check(self, block: EncodedBlock) -> str | None:
        if hashlib.sha256(block.payload).hexdigest() != block.sha256:
            return "sha256 mismatch"
        return None


class VerificationChain:
    """Ordered multi-layer chain; deterministic and exception-containing."""

    def __init__(self, layers: list[Layer]) -> None:
        if not layers:
            raise ValueError("chain needs at least one layer")
        self._layers = tuple(layers)

    @property
    def layer_names(self) -> tuple[str, ...]:
        return tuple(layer.name for layer in self._layers)

    def verify(self, block: EncodedBlock) -> ChainResult:
        for layer in self._layers:
            try:
                detail = layer.check(block)
            except Exception as exc:  # contained: one bad item/layer only
                return ChainResult(False, layer.name, f"layer error: {exc!r}")
            if detail is not None:
                return ChainResult(False, layer.name, detail)
        return ChainResult(True)


def default_chain() -> VerificationChain:
    return VerificationChain([FormatLayer(), SizeLayer(), ChecksumLayer(), DigestLayer()])
