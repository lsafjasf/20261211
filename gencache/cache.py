"""代际缓存核心：按 (service, generation) 隔离的键空间与 O(1) 失效。"""

from __future__ import annotations

import sys
import threading
import time
from dataclasses import dataclass
from typing import Any, Callable, Hashable, Optional

# 额外内存上限：64 MB
DEFAULT_MAX_MEMORY_BYTES = 64 * 1024 * 1024
# 旧批次物理扫描允许延后的时长：30 秒
DEFAULT_SWEEP_DEFER_SEC = 30.0
# 每条目簿记的固定开销估计（dict 槽位、索引、对象头）
_ENTRY_OVERHEAD_BYTES = 192


def _estimate_size(key: Hashable, value: Any) -> int:
    return _ENTRY_OVERHEAD_BYTES + sys.getsizeof(key) + sys.getsizeof(value)


@dataclass(frozen=True)
class CacheStats:
    entries: int
    used_bytes: int
    max_memory_bytes: int
    tombstoned_generations: int
    invalidated_keys: int
    swept_keys: int


@dataclass
class _Entry:
    value: Any
    size: int
    created_at: float


class GenerationCache:
    """按发布批次代际隔离的进程内缓存。

    - 写：键被放入 (service, generation, key) 命名空间，批间互不覆盖。
    - 读：默认命中当前代际；已盖墓碑的代际直接判 miss，O(1)。
    - 失效：仅记录墓碑，不触碰其他批次的任何键，立即收敛。
    - 清理：墓碑代际的物理删除由 sweep 延后执行（默认可延后 30 秒）。
    """

    def __init__(
        self,
        max_memory_bytes: int = DEFAULT_MAX_MEMORY_BYTES,
        sweep_defer_sec: float = DEFAULT_SWEEP_DEFER_SEC,
        time_fn: Callable[[], float] = time.monotonic,
    ) -> None:
        if max_memory_bytes <= 0:
            raise ValueError("max_memory_bytes must be positive")
        if sweep_defer_sec < 0:
            raise ValueError("sweep_defer_sec must be >= 0")
        self.max_memory_bytes = max_memory_bytes
        self.sweep_defer_sec = sweep_defer_sec
        self._time = time_fn
        self._lock = threading.RLock()
        self._entries: dict[tuple[str, int, Hashable], _Entry] = {}
        self._current_gen: dict[str, int] = {}
        # service -> {generation: 墓碑时间戳}
        self._tombstones: dict[str, dict[int, float]] = {}
        # (service, generation) -> 存活键数，失效统计用，O(1) 维护
        self._gen_counts: dict[tuple[str, int], int] = {}
        self._used_bytes = 0
        self._invalidated_keys = 0
        self._swept_keys = 0

    # ---------------- 代际管理 ----------------

    def current_generation(self, service: str) -> int:
        with self._lock:
            return self._current_gen.get(service, 0)

    def advance_generation(self, service: str) -> int:
        """发布新批次：该服务代际 +1 并返回新代际号。"""
        with self._lock:
            gen = self._current_gen.get(service, 0) + 1
            self._current_gen[service] = gen
            return gen

    # ---------------- 热点路径 ----------------

    def get(self, service: str, key: Hashable, generation: Optional[int] = None) -> Any:
        """读取键。已失效代际或不存在返回 None。全程 O(1)。"""
        with self._lock:
            gen = self._resolve_gen(service, generation)
            if gen in self._tombstones.get(service, ()):
                return None
            entry = self._entries.get((service, gen, key))
            return None if entry is None else entry.value

    def put(
        self, service: str, key: Hashable, value: Any, generation: Optional[int] = None
    ) -> bool:
        """写入键。目标代际已失效时拒绝写入并返回 False。"""
        with self._lock:
            gen = self._resolve_gen(service, generation)
            if gen in self._tombstones.get(service, ()):
                return False
            skey = (service, gen, key)
            old = self._entries.get(skey)
            if old is not None:
                self._used_bytes -= old.size
            else:
                gkey = (service, gen)
                self._gen_counts[gkey] = self._gen_counts.get(gkey, 0) + 1
            size = _estimate_size(key, value)
            self._entries[skey] = _Entry(value=value, size=size, created_at=self._time())
            self._used_bytes += size
            self._enforce_memory_cap()
            return True

    def _resolve_gen(self, service: str, generation: Optional[int]) -> int:
        if generation is not None:
            return generation
        return self._current_gen.get(service, 0)

    # ---------------- 失效 ----------------

    def invalidate(self, service: str, generation: int) -> int:
        """逻辑失效一个批次：O(1) 盖墓碑，立即对读收敛。

        返回该批次被逻辑失效的键数；不触碰其他任何批次的键。
        """
        with self._lock:
            gens = self._tombstones.setdefault(service, {})
            if generation in gens:
                return 0
            gens[generation] = self._time()
            count = self._gen_counts.get((service, generation), 0)
            self._invalidated_keys += count
            return count

    def is_invalidated(self, service: str, generation: int) -> bool:
        with self._lock:
            return generation in self._tombstones.get(service, ())

    # ---------------- 延后清扫 ----------------

    def sweep(self, force: bool = False) -> int:
        """物理删除到期的墓碑代际条目，返回删除条数。

        默认只清理墓碑年龄 >= sweep_defer_sec 的代际（旧批次扫描可延后
        30 秒）；force=True 时立即清理（内存告急或停机等场景）。
        墓碑本身保留，保证已失效代际的迟到读写仍被拒绝。
        """
        with self._lock:
            now = self._time()
            due: set[tuple[str, int]] = set()
            for service, gens in self._tombstones.items():
                for gen, ts in gens.items():
                    if force or now - ts >= self.sweep_defer_sec:
                        due.add((service, gen))
            if not due:
                return 0
            removed = 0
            for skey in [k for k in self._entries if (k[0], k[1]) in due]:
                self._remove(skey)
                removed += 1
            self._swept_keys += removed
            return removed

    def _remove(self, skey: tuple[str, int, Hashable]) -> None:
        entry = self._entries.pop(skey)
        self._used_bytes -= entry.size
        gkey = (skey[0], skey[1])
        remaining = self._gen_counts.get(gkey, 0) - 1
        if remaining > 0:
            self._gen_counts[gkey] = remaining
        else:
            self._gen_counts.pop(gkey, None)

    # ---------------- 内存上限 ----------------

    @property
    def used_bytes(self) -> int:
        with self._lock:
            return self._used_bytes

    def _enforce_memory_cap(self) -> None:
        """超出 64 MB 上限时：先强制清扫墓碑代际，再按最旧顺序淘汰。"""
        if self._used_bytes <= self.max_memory_bytes:
            return
        self.sweep(force=True)
        if self._used_bytes <= self.max_memory_bytes:
            return
        oldest_first = sorted(self._entries, key=lambda k: self._entries[k].created_at)
        for skey in oldest_first:
            if self._used_bytes <= self.max_memory_bytes:
                break
            self._remove(skey)

    # ---------------- 统计 ----------------

    def stats(self) -> CacheStats:
        with self._lock:
            return CacheStats(
                entries=len(self._entries),
                used_bytes=self._used_bytes,
                max_memory_bytes=self.max_memory_bytes,
                tombstoned_generations=sum(len(g) for g in self._tombstones.values()),
                invalidated_keys=self._invalidated_keys,
                swept_keys=self._swept_keys,
            )
