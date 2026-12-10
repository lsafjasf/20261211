"""Read path combining the paged index with locally isolated data blocks."""

from __future__ import annotations

import json
import os
from dataclasses import dataclass

from .index import LoadedIndex, load_index, locate_leaf
from .reader import Fault, ScanResult, scan_data_file


class KeyInFaultySegmentError(Exception):
    """Raised when a query lands inside an isolated faulty segment."""

    def __init__(self, key: bytes, fault: Fault) -> None:
        super().__init__(
            f"key {key!r} falls in faulty segment block={fault.block_id} "
            f"reason={fault.reason}"
        )
        self.key = key
        self.fault = fault


@dataclass(frozen=True)
class LookupOutcome:
    key: bytes
    found: bool
    value: bytes | None
    block_id: int | None
    entries_scanned: int
    pages_touched: int


class SparseIndexReader:
    """Opens a data file plus its index and serves isolated lookups."""

    def __init__(
        self,
        data_path: str,
        index_path: str,
        *,
        quarantine_path: str | None = None,
        block_cache_size: int = 256,
    ) -> None:
        self.data_path = data_path
        self.index_path = index_path
        self.quarantine_path = quarantine_path or data_path + ".quarantine.json"
        self.scan: ScanResult = scan_data_file(data_path)
        self.index: LoadedIndex = load_index(index_path)
        self._cache: dict[int, bytes] = {}
        self._cache_order: list[int] = []
        self._cache_limit = block_cache_size
        self._persist_quarantine()

    def _persist_quarantine(self) -> None:
        payload = {
            "data_file": os.path.basename(self.data_path),
            "healthy": self.scan.healthy,
            "faults": [
                {
                    "block_id": fault.block_id,
                    "offset": fault.offset,
                    "next_offset": fault.next_offset,
                    "lower_key": _b64(fault.lower_key),
                    "upper_key": _b64(fault.upper_key),
                    "reason": fault.reason,
                }
                for fault in self.scan.faults
            ],
        }
        with open(self.quarantine_path, "w", encoding="utf-8") as handle:
            json.dump(payload, handle, indent=2, sort_keys=True)

    def get(self, key: bytes) -> LookupOutcome:
        candidate, _ = locate_leaf(self.index, key)
        entries_scanned = self.index.entries_scanned
        pages_touched = self.index.pages_touched

        if candidate is None:
            return LookupOutcome(key, False, None, None, entries_scanned, pages_touched)

        # Local isolation: a fault only affects its own block key interval.
        # Keys outside that interval (e.g. before a salvaged lower bound)
        # must remain unaffected and resolve against healthy blocks.
        fault = self.scan.fault_by_block(candidate.block_id)
        if fault is not None and fault.covers(key):
            raise KeyInFaultySegmentError(key, fault)
        block = self.scan.block_by_id(candidate.block_id)
        if block is None:
            return LookupOutcome(key, False, None, None, entries_scanned, pages_touched)

        value = block.get(key)
        return LookupOutcome(
            key=key,
            found=value is not None,
            value=value,
            block_id=block.block_id,
            entries_scanned=entries_scanned,
            pages_touched=pages_touched,
        )

    def cache_stats(self) -> dict[str, int]:
        return {"cached_blocks": len(self._cache), "cache_limit": self._cache_limit}


def _b64(value: bytes | None) -> str | None:
    if value is None:
        return None
    import base64

    return base64.b64encode(value).decode("ascii")
