"""SparseFile: thread-safe sparse file with layout reorganization support."""

import os
import threading
from typing import List, Tuple

from .layout import DATA, HOLE, Extent, ExtentMap
from .store import BLOCK, DataStore, read_index, write_index


class RWLock:
    """Writer-preferring readers-writer lock.

    Once a writer queues, new readers wait behind it, so the atomic
    layout swap at the end of a reorg can never starve.  Readers only
    stall for the swap itself (microseconds), never for the copy phase.
    """

    def __init__(self):
        self._cond = threading.Condition()
        self._readers = 0
        self._writer = False
        self._waiting_writers = 0

    def acquire_read(self):
        with self._cond:
            while self._writer or self._waiting_writers:
                self._cond.wait()
            self._readers += 1

    def release_read(self):
        with self._cond:
            self._readers -= 1
            if self._readers == 0:
                self._cond.notify_all()

    def acquire_write(self):
        with self._cond:
            self._waiting_writers += 1
            try:
                while self._writer or self._readers:
                    self._cond.wait()
                self._writer = True
            finally:
                self._waiting_writers -= 1

    def release_write(self):
        with self._cond:
            self._writer = False
            self._cond.notify_all()

    def read_locked(self):
        lock = self

        class _Ctx:
            def __enter__(self):
                lock.acquire_read()

            def __exit__(self, *exc):
                lock.release_read()

        return _Ctx()

    def write_locked(self):
        lock = self

        class _Ctx:
            def __enter__(self):
                lock.acquire_write()

            def __exit__(self, *exc):
                lock.release_write()

        return _Ctx()


class SparseFile:
    def __init__(self, path: str, layout: ExtentMap, store: DataStore):
        self.path = path
        self._layout = layout
        self._store = store
        self._lock = RWLock()
        self._generation = 0  # bumped on every layout mutation
        self._closed = False
        self._reorg_lock = threading.Lock()

    @classmethod
    def create(cls, path: str) -> "SparseFile":
        store = DataStore.create(path + ".data")
        return cls(path, ExtentMap(), store)

    @classmethod
    def open(cls, path: str) -> "SparseFile":
        size, extents, data_size, checksums = read_index(path + ".idx")
        store = DataStore.open(path + ".data", data_size, checksums)
        return cls(path, ExtentMap(extents, size), store)

    def sync(self) -> None:
        with self._lock.read_locked():
            self._store.fsync()
            write_index(self.path + ".idx", self._layout.size,
                        self._layout.extents, self._store)

    def close(self) -> None:
        if not self._closed:
            self._store.close()
            self._closed = True

    @property
    def size(self) -> int:
        return self._layout.size

    @property
    def generation(self) -> int:
        return self._generation

    def write(self, off: int, data: bytes) -> None:
        """Atomically replace [off, off+len(data)) with ``data``."""
        if not data:
            return
        with self._lock.write_locked():
            data_off = self._store.append(data)
            self._layout.replace(off, off + len(data), DATA, data_off)
            self._generation += 1

    def punch_hole(self, off: int, length: int) -> None:
        """Replace [off, off+length) with a hole (merging neighbours)."""
        if length <= 0:
            return
        with self._lock.write_locked():
            self._layout.replace(off, off + length, HOLE)
            self._generation += 1

    def read(self, off: int, length: int) -> bytes:
        """Read the valid byte view; holes return zero bytes."""
        if length <= 0:
            return b""
        with self._lock.read_locked():
            layout = self._layout
            store = self._store
            if off >= layout.size:
                return b""
            parts: List[bytes] = []
            for extent, cs, ce in layout.iter_range(off, off + length):
                if extent.kind == HOLE:
                    parts.append(b"\x00" * (ce - cs))
                else:
                    parts.append(store.read(extent.data_off + (cs - extent.start), ce - cs))
            return b"".join(parts)

    def verify(self) -> List[Tuple[int, int]]:
        """Locate corrupted intervals in file coordinates.

        Every DATA block whose CRC32 mismatches is reported; adjacent bad
        blocks are merged into a single interval, clipped to the extent
        they belong to.  Returns sorted, disjoint ``(start, end)`` pairs.
        """
        bad: List[Tuple[int, int]] = []
        with self._lock.read_locked():
            layout = self._layout
            store = self._store
            for extent in layout.extents:
                if extent.kind != DATA:
                    continue
                first_block = extent.data_off // BLOCK
                nblocks = -(-extent.length // BLOCK)
                for b in store.verify_blocks(first_block, nblocks):
                    bs = max(extent.start + (b - first_block) * BLOCK, extent.start)
                    be = min(extent.start + (b - first_block) * BLOCK + BLOCK, extent.end)
                    if bad and bad[-1][1] >= bs:
                        bad[-1] = (bad[-1][0], max(bad[-1][1], be))
                    else:
                        bad.append((bs, be))
        return bad

    def _snapshot(self):
        with self._lock.read_locked():
            return self._generation, self._layout.snapshot(), self._store

    def _swap_locked(self, layout: ExtentMap, store: DataStore,
                     new_data_path: str, new_idx_path: str) -> None:
        """Swap layout+store; caller must hold the write lock."""
        os.replace(new_data_path, self.path + ".data")
        os.replace(new_idx_path, self.path + ".idx")
        store.data_path = self.path + ".data"
        self._layout = layout
        self._store = store
        self._generation += 1
        # The old store's fd stays open for in-flight readers; the GC
        # closes it once they drain.  Its path has been replaced.

    def _install_layout(self, generation: int, layout: ExtentMap, store: DataStore,
                        new_data_path: str, new_idx_path: str) -> bool:
        """Atomically swap layout+store if no write raced the reorg."""
        with self._lock.write_locked():
            if self._generation != generation:
                return False
            self._swap_locked(layout, store, new_data_path, new_idx_path)
        return True
