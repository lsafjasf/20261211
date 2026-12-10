"""Streaming reader that validates blocks and isolates faulty segments."""

from __future__ import annotations

from dataclasses import dataclass, field

from .codec import BLOCK_FIXED_SIZE, decode_key, unpack_u32
from .datafile import (
    Block,
    ChecksumMismatchError,
    DataFormatError,
    MonotonicityViolationError,
    TruncatedBlockError,
    decode_block,
)


@dataclass(frozen=True)
class Fault:
    """A localized faulty segment covering exactly one block's key range."""

    block_id: int
    offset: int
    next_offset: int
    lower_key: bytes | None
    upper_key: bytes | None
    reason: str

    def covers(self, key: bytes) -> bool:
        if self.lower_key is not None and key < self.lower_key:
            return False
        if self.upper_key is not None and key >= self.upper_key:
            return False
        return True


@dataclass
class ScanResult:
    """Outcome of a full data-file validation pass."""

    blocks: list[Block] = field(default_factory=list)
    faults: list[Fault] = field(default_factory=list)
    file_size: int = 0
    healthy: bool = True
    _block_index: dict[int, Block] = field(default_factory=dict, repr=False)
    _fault_index: dict[int, Fault] = field(default_factory=dict, repr=False)

    def block_by_id(self, block_id: int) -> Block | None:
        return self._block_index.get(block_id)

    def fault_by_block(self, block_id: int) -> Fault | None:
        return self._fault_index.get(block_id)

    def finalize(self) -> None:
        self._block_index = {block.block_id: block for block in self.blocks}
        self._fault_index = {fault.block_id: fault for fault in self.faults}
        self.healthy = not self.faults

    def fault_for_key(self, key: bytes) -> Fault | None:
        for fault in self.faults:
            if fault.covers(key):
                return fault
        return None


def _salvage_first_key(buf: bytes, offset: int) -> bytes | None:
    """Best-effort first-key extraction from an otherwise unreadable header."""
    try:
        key, _ = decode_key(buf, offset + 14)
        return key
    except Exception:
        return None


def _declared_frame_end(buf: bytes, offset: int, file_size: int) -> int:
    """Find where this frame claims to end, or the file end if truncated."""
    if len(buf) - offset < BLOCK_FIXED_SIZE:
        return file_size
    try:
        first_key, header_end = decode_key(buf, offset + 14)
        del first_key
        payload_len = unpack_u32(buf, offset + 10)
        declared = header_end + 4 + payload_len + 4
    except Exception:
        return file_size
    return min(declared, file_size)


def scan_data_file(path: str) -> ScanResult:
    """Validate every block and keep faulty segments strictly local."""
    with open(path, "rb") as handle:
        buf = handle.read()

    result = ScanResult(file_size=len(buf))
    offset = 0
    block_id = 0
    # First key of the next healthy/faulty block defines each fault's upper bound.
    pending_faults: list[dict[str, object]] = []

    while offset < len(buf):
        try:
            block = decode_block(buf, offset, block_id)
        except TruncatedBlockError as exc:
            # An incomplete segment: truncated header or payload. It ends at EOF
            # because we cannot trust a length inside a torn frame.
            lower_key = _salvage_first_key(buf, offset)
            pending_faults.append(
                {
                    "block_id": block_id,
                    "offset": offset,
                    "next_offset": len(buf),
                    "lower_key": lower_key,
                    "reason": f"incomplete_segment: {exc}",
                }
            )
            break
        except (ChecksumMismatchError, MonotonicityViolationError) as exc:
            end = _declared_frame_end(buf, offset, len(buf))
            lower_key = _salvage_first_key(buf, offset)
            pending_faults.append(
                {
                    "block_id": block_id,
                    "offset": offset,
                    "next_offset": end,
                    "lower_key": lower_key,
                    "reason": type(exc).__name__,
                }
            )
            offset = end
            block_id += 1
            continue
        except DataFormatError as exc:
            # Unparseable frame (bad magic/version): isolate to EOF conservatively.
            pending_faults.append(
                {
                    "block_id": block_id,
                    "offset": offset,
                    "next_offset": len(buf),
                    "lower_key": _salvage_first_key(buf, offset),
                    "reason": f"unparseable: {exc}",
                }
            )
            break

        # Close any pending faults using this healthy block's first key.
        for item in pending_faults:
            result.faults.append(
                Fault(
                    block_id=item["block_id"],  # type: ignore[arg-type]
                    offset=item["offset"],  # type: ignore[arg-type]
                    next_offset=item["next_offset"],  # type: ignore[arg-type]
                    lower_key=item["lower_key"],  # type: ignore[arg-type]
                    upper_key=block.first_key,
                    reason=item["reason"],  # type: ignore[arg-type]
                )
            )
        pending_faults.clear()
        result.blocks.append(block)
        offset = block.offset + _frame_length(buf, block.offset)
        block_id += 1

    for item in pending_faults:
        result.faults.append(
            Fault(
                block_id=item["block_id"],  # type: ignore[arg-type]
                offset=item["offset"],  # type: ignore[arg-type]
                next_offset=item["next_offset"],  # type: ignore[arg-type]
                lower_key=item["lower_key"],  # type: ignore[arg-type]
                upper_key=None,
                reason=item["reason"],  # type: ignore[arg-type]
            )
        )

    result.finalize()
    return result


def _frame_length(buf: bytes, offset: int) -> int:
    """Recompute a validated frame's on-disk length."""
    _, header_end = decode_key(buf, offset + 14)
    payload_len = unpack_u32(buf, offset + 10)
    # header_end points at prev_crc; frame = header + prev_crc(4) + payload + crc(4)
    return (header_end - offset) + 4 + payload_len + 4
