"""Small Linux RSS sampling helper without third-party dependencies."""

from __future__ import annotations

import gc
import os
import resource


def current_rss_bytes() -> int:
    """Return current resident set size in bytes.

    Linux reads ``/proc/self/statm``.  Other Unix-like platforms fall back
    to the max RSS reported by ``getrusage`` (in KiB on Linux).
    """
    try:
        with open("/proc/self/statm", "r", encoding="ascii") as handle:
            size_text, resident_text = handle.read().split()[:2]
        page_size = os.sysconf("SC_PAGE_SIZE")
        return int(resident_text) * page_size
    except (OSError, ValueError):
        usage = resource.getrusage(resource.RUSAGE_SELF)
        return int(usage.ru_maxrss) * 1024


def current_rss_mib() -> float:
    return current_rss_bytes() / (1024 * 1024)


def force_gc_rounds(rounds: int = 2) -> None:
    for _ in range(max(0, rounds)):
        gc.collect()


def release_libc_heap() -> int | None:
    """Ask glibc to return free heap pages where supported.

    Returns the libc ``malloc_trim`` result when available, otherwise ``None``.
    """
    try:
        import ctypes

        libc = ctypes.CDLL("libc.so.6", use_errno=True)
        if hasattr(libc, "malloc_trim"):
            libc.malloc_trim.argtypes = [ctypes.c_size_t]
            libc.malloc_trim.restype = ctypes.c_int
            return int(libc.malloc_trim(0))
    except OSError:
        return None
