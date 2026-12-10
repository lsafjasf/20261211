"""Append-only JSON-lines journal shared by master and workers.

Every event is a single ``os.write`` of one small line to a file opened
with ``O_APPEND``, which is atomic on Linux for these sizes, so events
from many processes never interleave.  Timestamps use
``CLOCK_MONOTONIC`` so events from different processes are comparable.
"""

from __future__ import annotations

import json
import os
import time


class Journal:
    def __init__(self, path: str, src: str, gen: int = -1):
        self._fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_APPEND, 0o644)
        self._src = src
        self._gen = gen

    def event(self, ev: str, **fields) -> None:
        rec = {
            "t": time.monotonic(),
            "wall": time.time(),
            "src": self._src,
            "pid": os.getpid(),
            "gen": self._gen,
            "ev": ev,
        }
        rec.update(fields)
        line = json.dumps(rec, separators=(",", ":")).encode() + b"\n"
        os.write(self._fd, line)

    def close(self) -> None:
        os.close(self._fd)


def read_events(path: str):
    """Yield all journal events in file order."""
    if not os.path.exists(path):
        return
    with open(path, "r", encoding="utf-8") as fh:
        for line in fh:
            line = line.strip()
            if line:
                yield json.loads(line)
