"""Byte-bounded LRU cache used as the first memory-pressure relief valve."""

from __future__ import annotations

from collections import OrderedDict

from .levels import Level, Priority


class BoundedLRUCache:
    """LRU cache with a hard resident-byte budget.

 ``max_bytes`` is enforced on every write, so the cache alone can never
 push the process past its RSS budget. :meth:`trim_for_level` proactively
 evicts the coldest fraction of entries when pressure rises; keys marked
 protected (the key space of critical traffic) are evicted only as a last
 resort so critical hit rate survives a pressure event.
 """

    # Fraction of resident bytes released at each non-normal level.
    TRIM_FRACTIONS = {
        Level.NORMAL: 0.0,
        Level.ELEVATED: 0.15,
        Level.HIGH: 0.30,
        Level.CRITICAL: 0.55,
    }

    def __init__(self, max_bytes: int) -> None:
        if max_bytes <= 0:
            raise ValueError("max_bytes must be positive")
        self._base_max_bytes = max_bytes
        self.max_bytes = max_bytes
        self._data: "OrderedDict[object, object]" = OrderedDict()
        self._sizes: dict[object, int] = {}
        self._protected: set[object] = set()
        self.used_bytes = 0
        self.hits = 0
        self.misses = 0

    @property
    def base_max_bytes(self) -> int:
        return self._base_max_bytes

    def __len__(self) -> int:
        return len(self._data)

    def mark_protected(self, key: object) -> None:
        """Keep ``key`` ahead of ordinary entries during pressure trims."""

        self._protected.add(key)

    def get(self, key: object) -> object | None:
        if key in self._data:
            self._data.move_to_end(key)
            self.hits += 1
            return self._data[key]
        self.misses += 1
        return None

    def put(self, key: object, value: object, size_bytes: int) -> None:
        if size_bytes <= 0:
            raise ValueError("size_bytes must be positive")
        if size_bytes > self.max_bytes:
            raise ValueError("entry larger than cache budget")
        if key in self._data:
            self._data.move_to_end(key)
            self.used_bytes -= self._sizes.pop(key)
        self._data[key] = value
        self._sizes[key] = size_bytes
        self.used_bytes += size_bytes
        self._enforce_budget()

    def _evict_one(self, include_protected: bool) -> bool:
        for key in self._data:
            if include_protected or key not in self._protected:
                self.used_bytes -= self._sizes.pop(key)
                self._data.pop(key)
                return True
        return False

    def _enforce_budget(self) -> None:
        while self.used_bytes > self.max_bytes and self._evict_one(False):
            pass
        while self.used_bytes > self.max_bytes and self._evict_one(True):
            pass

    def trim_for_level(self, level: Level, *, allow_protected: bool = True) -> int:
        """Release the configured cold fraction for ``level``.

 Protected keys are skipped while unprotected cold entries remain; they
 are only touched when ``allow_protected`` is set and nothing else is
 left. Returns the number of bytes released.
 """

        fraction = self.TRIM_FRACTIONS[level]
        if fraction <= 0:
            return 0
        target_release = int(self.used_bytes * fraction)
        before = self.used_bytes
        while before - self.used_bytes < target_release and self._evict_one(False):
            pass
        if allow_protected:
            while before - self.used_bytes < target_release and self._evict_one(True):
                pass
        return before - self.used_bytes

    def evict_for_hard_limit(self) -> int:
        """Evict one entry, protected keys included; bytes released or zero."""

        before = self.used_bytes
        self._evict_one(True)
        return before - self.used_bytes

    def set_budget(self, max_bytes: int) -> None:
        """Shrink (or restore) the resident budget and enforce immediately."""

        if max_bytes <= 0:
            raise ValueError("max_bytes must be positive")
        self.max_bytes = max_bytes
        self._enforce_budget()

    def restore_budget(self) -> None:
        self.set_budget(self._base_max_bytes)

    def hit_rate(self) -> float:
        total = self.hits + self.misses
        return self.hits / total if total else 0.0

    @staticmethod
    def priority_hot_key(priority: Priority, index: int) -> tuple[int, int]:
        """Deterministic synthetic key used by the simulation harness."""

        return (int(priority), int(index))
