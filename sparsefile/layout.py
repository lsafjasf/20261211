"""Extent map for a sparse file.

The logical file is covered by a sorted list of non-overlapping extents.
Each extent is either a HOLE (reads as zero) or DATA (backed by bytes in
the data store at ``data_off``).  Invariants:

* extents are sorted by ``start`` and contiguously cover ``[0, size)``
* no two adjacent HOLE extents (holes are always merged)
* DATA extents are never partially overwritten without being split first
"""

from bisect import bisect_right
from typing import Iterator, List, NamedTuple, Tuple

HOLE = 0
DATA = 1


class Extent(NamedTuple):
    start: int
    end: int
    kind: int
    data_off: int  # backing-store offset; meaningful only for DATA

    @property
    def length(self) -> int:
        return self.end - self.start


class ExtentMap:
    """Mutable extent map; callers serialize access externally."""

    def __init__(self, extents: List[Extent] = None, size: int = 0):
        self.extents: List[Extent] = list(extents) if extents else []
        self.size = size
        self._starts: List[int] = [e.start for e in self.extents]

    def _index_of(self, pos: int) -> int:
        """Index of the extent containing ``pos`` (pos < size required)."""
        idx = bisect_right(self._starts, pos) - 1
        if idx < 0:
            raise IndexError("position outside extent map")
        return idx

    def iter_range(self, start: int, end: int) -> Iterator[Tuple[Extent, int, int]]:
        """Yield ``(extent, clip_start, clip_end)`` intersecting [start, end)."""
        if start >= end or not self.extents:
            return
        end = min(end, self.size)
        i = self._index_of(start)
        exts = self.extents
        while i < len(exts) and exts[i].start < end:
            e = exts[i]
            yield e, max(e.start, start), min(e.end, end)
            i += 1

    def snapshot(self) -> "ExtentMap":
        return ExtentMap(list(self.extents), self.size)

    def _extend_to(self, new_size: int) -> None:
        if new_size <= self.size:
            return
        if self.extents and self.extents[-1].kind == HOLE:
            last = self.extents[-1]
            self.extents[-1] = Extent(last.start, new_size, HOLE, 0)
        else:
            self.extents.append(Extent(self.size, new_size, HOLE, 0))
            self._starts.append(self.size)
        self.size = new_size

    def replace(self, start: int, end: int, kind: int, data_off: int = 0) -> List[Extent]:
        """Replace [start, end) with a single extent of ``kind``.

        Overlapping extents are split at the boundaries and the covered
        portion is discarded.  Returns the DATA extents that were fully or
        partially replaced (callers may reclaim their storage).
        """
        if not (0 <= start < end):
            raise ValueError("invalid range")
        if end > self.size:
            self._extend_to(end)
        exts = self.extents
        i = self._index_of(start)
        j = self._index_of(end - 1)
        freed = [e for e in exts[i : j + 1] if e.kind == DATA]
        new: List[Extent] = []
        left = exts[i]
        if left.start < start:
            new.append(Extent(left.start, start, left.kind, left.data_off))
        new.append(Extent(start, end, kind, data_off))
        right = exts[j]
        if right.end > end:
            off = right.data_off + (end - right.start) if right.kind == DATA else 0
            new.append(Extent(end, right.end, right.kind, off))
        exts[i : j + 1] = new
        self._starts[i : j + 1] = [e.start for e in new]
        self._merge_holes_around(i, len(new))
        return freed

    def _merge_holes_around(self, idx: int, count: int) -> None:
        exts = self.extents
        lo = idx
        while lo > 0 and exts[lo - 1].kind == HOLE and exts[lo].kind == HOLE:
            lo -= 1
        hi = idx + count - 1
        while hi + 1 < len(exts) and exts[hi].kind == HOLE and exts[hi + 1].kind == HOLE:
            hi += 1
        if lo == hi:
            return
        merged: List[Extent] = []
        k = lo
        while k <= hi:
            e = exts[k]
            if e.kind == HOLE:
                s = e.start
                while k <= hi and exts[k].kind == HOLE:
                    k += 1
                merged.append(Extent(s, exts[k - 1].end, HOLE, 0))
            else:
                merged.append(e)
                k += 1
        exts[lo : hi + 1] = merged
        self._starts[lo : hi + 1] = [e.start for e in merged]

    def check_invariants(self) -> None:
        pos = 0
        prev_kind = None
        for e in self.extents:
            assert e.start == pos, f"gap/overlap at {e}"
            assert e.end > e.start, f"empty extent {e}"
            assert not (e.kind == HOLE and prev_kind == HOLE), f"adjacent holes at {e}"
            pos = e.end
            prev_kind = e.kind
        assert pos == self.size, "extents do not cover file size"
