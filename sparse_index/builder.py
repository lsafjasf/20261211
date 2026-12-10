"""High-level build pipeline: sorted records -> data file + paged index."""

from __future__ import annotations

from .datafile import DataFileWriter
from .index import BuiltIndex, LeafEntry, build_index, write_index
from .reader import scan_data_file


class UnsortedInputError(ValueError):
    """Raised when caller-supplied records are not globally sorted/unique."""


def build(
    records: list[tuple[bytes, bytes]],
    data_path: str,
    index_path: str,
    *,
    records_per_block: int = 64,
) -> BuiltIndex:
    """Validate, persist, scan, and index a complete sorted record set."""
    _validate_records(records)
    with DataFileWriter(data_path, records_per_block) as writer:
        sparse = writer.write_all(records)

    # Build-time scan proves the freshly written file passes all checks.
    scan = scan_data_file(data_path)
    if not scan.healthy:
        raise RuntimeError("freshly written data file reported faults")

    entries = [
        LeafEntry(first_key=first_key, offset=offset, block_id=block_id)
        for first_key, offset, block_id in sparse
    ]
    built = build_index(entries)
    write_index(index_path, built)
    return built


def _validate_records(records: list[tuple[bytes, bytes]]) -> None:
    if not records:
        raise ValueError("at least one record is required")
    previous: bytes | None = None
    for key, _value in records:
        if not isinstance(key, (bytes, bytearray)):
            raise UnsortedInputError("keys must be bytes")
        if previous is not None and key <= previous:
            raise UnsortedInputError(
                f"records must be strictly sorted; {key!r} follows {previous!r}"
            )
        previous = key
