"""基于发布批次代际的缓存失效框架。

核心思想：每个服务的键都打上 (service, generation) 代际标签，
失效操作只是给某个代际盖上墓碑（tombstone），O(1) 完成、立即对读可见，
不同批次之间物理隔离，跨批次键污染为零。
"""

from gencache.cache import (
    DEFAULT_MAX_MEMORY_BYTES,
    DEFAULT_SWEEP_DEFER_SEC,
    CacheStats,
    GenerationCache,
)
from gencache.sweeper import Sweeper

__all__ = [
    "DEFAULT_MAX_MEMORY_BYTES",
    "DEFAULT_SWEEP_DEFER_SEC",
    "CacheStats",
    "GenerationCache",
    "Sweeper",
]
