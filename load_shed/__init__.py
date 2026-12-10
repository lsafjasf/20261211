"""Tiered memory-pressure load shedding.

The package is deliberately dependency-free so it can be embedded in a
service and exercised with the standard-library test suite.
"""

from .levels import Level, Priority
from .memory import MemoryMonitor, read_proc_rss
from .cache import BoundedLRUCache
from .shedder import TieredShedder

__all__ = [
    "Level",
    "Priority",
    "MemoryMonitor",
    "read_proc_rss",
    "BoundedLRUCache",
    "TieredShedder",
]
