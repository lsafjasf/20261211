"""Single-level sparse index baseline used to measure scan-volume overhead."""

from __future__ import annotations

from dataclasses import dataclass

from .index import LeafEntry


@dataclass
class FlatIndex:
    """Reference implementation: one sorted array of all sparse entries."""

    entries: list[LeafEntry]
    entries_scanned: int = 0

    def locate(self, key: bytes) -> LeafEntry | None:
        lo, hi = 0, len(self.entries)
        self.entries_scanned = 0
        while lo < hi:
            mid = (lo + hi) // 2
            self.entries_scanned += 1
            if self.entries[mid].first_key <= key:
                lo = mid + 1
            else:
                hi = mid
        if lo == 0:
            return None
        return self.entries[lo - 1]


def flat_entries_from_loaded(loaded) -> FlatIndex:
    entries: list[LeafEntry] = []
    for page in sorted(
        (page for page in loaded.pages if page.level == 0),
        key=lambda item: item.page_id,
    ):
        entries.extend(page.leaf_entries)
    return FlatIndex(entries=entries)
