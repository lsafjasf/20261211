from __future__ import annotations

from pathlib import Path

from lsmguard.sstable import summary_path_for
from lsmguard.summary import FILE_HEADER


def summary_slots(data_path: Path) -> dict[str, tuple[int, int]]:
    raw = summary_path_for(data_path).read_bytes()
    (
        _magic,
        _version,
        _flags,
        _generation,
        a_off,
        a_len,
        _a_crc,
        b_off,
        b_len,
        _b_crc,
        _header_crc,
    ) = FILE_HEADER.unpack(raw[: FILE_HEADER.size])
    return {"A": (a_off, a_len), "B": (b_off, b_len)}


def corrupt_summary_copy(
    data_path: Path, copy: str, *, relative_offset: int = 8, mask: int = 0xA5
) -> None:
    path = summary_path_for(data_path)
    raw = bytearray(path.read_bytes())
    offset, length = summary_slots(data_path)[copy]
    if relative_offset < 0:
        relative_offset += length
    position = offset + relative_offset
    raw[position] ^= mask
    path.write_bytes(raw)


def corrupt_summary_header(data_path: Path) -> None:
    path = summary_path_for(data_path)
    raw = bytearray(path.read_bytes())
    raw[20] ^= 0x5A
    path.write_bytes(raw)


def corrupt_data_payload(data_path: Path) -> None:
    raw = bytearray(data_path.read_bytes())
    # Block 0 starts at byte 64; byte 70 is inside its fixed header.
    raw[70] ^= 0xFF
    data_path.write_bytes(raw)
