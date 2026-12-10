"""Layout reorganization for sparse files.

Compacts live data, drops dead bytes and merges adjacent DATA extents
without ever changing the valid byte view.

Each pass snapshots the extent map and copies only the DATA runs it has
not copied before (the backing store is append-only, so an unchanged
``(data_off, length)`` key still names the same bytes).  The pass then
atomically swaps layout+files under the write lock.  Concurrent writes
merely invalidate a pass; the delta cache makes every retry cheap, and
the final pass runs under the write lock so termination is guaranteed.
Readers keep reading healthy segments from the old store throughout.
"""

import os
import time
from typing import Dict, List, NamedTuple, Tuple

from .layout import DATA, HOLE, Extent, ExtentMap
from .store import DataStore, write_index

COPY_CHUNK = 4 << 20  # 4 MiB streaming buffer keeps RSS flat


class ReorgResult(NamedTuple):
    bytes_copied: int
    seconds: float
    passes: int
    extents_before: int
    extents_after: int
    copy_seconds: float = 0.0  # streaming-copy phase only (excludes fsync)

    @property
    def throughput(self) -> float:
        """Copy-phase throughput; comparable to a raw streaming copy."""
        t = self.copy_seconds or self.seconds
        return self.bytes_copied / t if t > 0 else 0.0


def _run_chunks(store: DataStore, run: List[Extent]):
    for e in run:
        pos = e.data_off
        remaining = e.length
        while remaining > 0:
            n = min(COPY_CHUNK, remaining)
            yield os.pread(store.fd, n, pos)
            pos += n
            remaining -= n


def _build_layout(layout: ExtentMap, store: DataStore, cand: DataStore,
                  run_cache: Dict[tuple, int]) -> Tuple[List[Extent], int]:
    """Copy not-yet-copied runs into ``cand``; return new extents."""
    new_extents: List[Extent] = []
    copied = 0
    i = 0
    extents = layout.extents
    while i < len(extents):
        e = extents[i]
        if e.kind == HOLE:
            new_extents.append(e)
            i += 1
            continue
        j = i
        while j + 1 < len(extents) and extents[j + 1].kind == DATA:
            j += 1
        run = extents[i : j + 1]
        key = tuple((x.data_off, x.length) for x in run)
        cand_off = run_cache.get(key)
        if cand_off is None:
            cand_off = cand.write_stream(_run_chunks(store, run))
            run_cache[key] = cand_off
            copied += sum(x.length for x in run)
        new_extents.append(Extent(run[0].start, run[-1].end, DATA, cand_off))
        i = j + 1
    return new_extents, copied


def reorganize(sf, max_passes: int = 8) -> ReorgResult:
    """Compact ``sf``; the valid byte view is preserved across the swap."""
    with sf._reorg_lock:
        start = time.monotonic()
        extents_before = len(sf._layout.extents)
        cand = DataStore.create(sf.path + ".data.reorg")
        idx_path = sf.path + ".idx.reorg"
        run_cache: Dict[tuple, int] = {}
        total_copied = 0
        copy_total = 0.0
        for pass_no in range(1, max_passes + 1):
            if pass_no == max_passes:
                # Final pass under the write lock: the swap cannot be
                # raced, and delta reuse keeps the locked copy tiny.
                with sf._lock.write_locked():
                    layout = sf._layout.snapshot()
                    copy_start = time.monotonic()
                    new_extents, copied = _build_layout(
                        layout, sf._store, cand, run_cache)
                    copy_total += time.monotonic() - copy_start
                    total_copied += copied
                    os.fsync(cand.fd)
                    write_index(idx_path, layout.size, new_extents, cand)
                    sf._swap_locked(ExtentMap(new_extents, layout.size), cand,
                                    sf.path + ".data.reorg", idx_path)
                return ReorgResult(total_copied, time.monotonic() - start,
                                   pass_no, extents_before, len(new_extents),
                                   copy_total)
            generation, layout, store = sf._snapshot()
            copy_start = time.monotonic()
            new_extents, copied = _build_layout(layout, store, cand, run_cache)
            copy_total += time.monotonic() - copy_start
            total_copied += copied
            os.fsync(cand.fd)
            write_index(idx_path, layout.size, new_extents, cand)
            if sf._install_layout(generation, ExtentMap(new_extents, layout.size),
                                  cand, sf.path + ".data.reorg", idx_path):
                return ReorgResult(total_copied, time.monotonic() - start,
                                   pass_no, extents_before, len(new_extents),
                                   copy_total)
        raise AssertionError("unreachable")
