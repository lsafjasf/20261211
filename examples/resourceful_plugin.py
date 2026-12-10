"""A resource-heavy example plugin used by tests and the SLO validator.

The plugin deliberately owns three kinds of resources that must be reclaimed
when its generation is unloaded:

* a real temporary file descriptor wrapped in a tracked handle;
* a synthetic handle with an explicit ``close`` method;
* a recurring callback and a long-running background worker thread.

It also allocates a configurable memory buffer so the memory-regression check
can cycle many generations and prove old plugin graphs are released.
"""

from __future__ import annotations

import os
import tempfile
import threading
import time
from typing import Any

from plugin_runtime import BasePlugin, PluginContext


class SyntheticHandle:
    """In-memory handle used to make ledger closure directly observable."""

    def __init__(self, name: str) -> None:
        self.name = name
        self.closed = False
        self.close_count = 0

    def close(self) -> None:
        self.close_count += 1
        self.closed = True


def _close_temporary_file(resource: tuple[Any, str]) -> None:
    file_object, path = resource
    try:
        file_object.close()
    finally:
        try:
            os.unlink(path)
        except FileNotFoundError:
            pass


class ResourcefulPlugin(BasePlugin):
    """Observable plugin whose lifecycle counters survive until inspection."""

    def __init__(
        self,
        *,
        buffer_mib: int = 8,
        tick_interval: float = 0.01,
        real_file: bool = True,
    ) -> None:
        self.buffer_mib = buffer_mib
        self.tick_interval = tick_interval
        self.real_file_enabled = real_file

        self.generation_id: int | None = None
        self.context: PluginContext | None = None
        self.buffer: bytearray | None = None

        self.call_count = 0
        self.tick_count = 0
        self.long_loops = 0
        self.initialize_count = 0
        self.shutdown_count = 0
        self.stopped = False

        self._lock = threading.Lock()
        self.synthetic_handle = SyntheticHandle("synthetic")
        self.file_object: Any = None
        self.temp_path: str | None = None
        self.file_handle = None
        self.synthetic_tracked_handle = None
        self.heartbeat_task = None
        self.worker_task = None

    def initialize(self, context: PluginContext) -> None:
        self.context = context
        self.generation_id = context.generation_id
        self.initialize_count += 1

        self.buffer = bytearray(self.buffer_mib * 1024 * 1024)
        if self.buffer:
            self.buffer[0] = context.generation_id & 0xFF
            self.buffer[-1] = (context.generation_id + 1) & 0xFF

        self.synthetic_tracked_handle = context.open_handle(
            "synthetic-handle", self.synthetic_handle
        )

        if self.real_file_enabled:
            descriptor, path = tempfile.mkstemp(
                prefix=f"plugin-g{context.generation_id}-", suffix=".dat"
            )
            os.close(descriptor)
            file_object = open(path, "r+b")  # noqa: SIM115 - closed by ledger
            file_object.write(f"generation={context.generation_id}\n".encode())
            file_object.flush()
            self.file_object = file_object
            self.temp_path = path
            self.file_handle = context.open_handle(
                "temporary-file",
                (file_object, path),
                _close_temporary_file,
            )

        self.heartbeat_task = context.start_background(
            "heartbeat",
            self._heartbeat,
            interval=self.tick_interval,
        )
        self.worker_task = context.start_background(
            "long-worker",
            self._long_worker,
        )

    def _heartbeat(self, stop_event: threading.Event) -> None:
        with self._lock:
            self.tick_count += 1

    def _long_worker(self, stop_event: threading.Event) -> None:
        while not stop_event.wait(0.01):
            with self._lock:
                self.long_loops += 1

    def invoke(
        self,
        method: str,
        args: tuple[Any, ...],
        kwargs: dict[str, Any],
        context: PluginContext,
    ) -> dict[str, Any]:
        with self._lock:
            self.call_count += 1
            call_number = self.call_count
            tick_count = self.tick_count
            long_loops = self.long_loops

        if method == "ping":
            return {
                "generation": context.generation_id,
                "call_number": call_number,
                "tick_count": tick_count,
                "long_loops": long_loops,
                "buffer_mib": self.buffer_mib,
            }

        if method == "slow":
            delay = float(args[0]) if args else 0.1
            time.sleep(delay)
            return {
                "generation": context.generation_id,
                "slept_seconds": delay,
                "call_number": call_number,
            }

        if method == "touch_buffer":
            assert self.buffer is not None
            return {
                "generation": context.generation_id,
                "buffer_size": len(self.buffer),
                "first_byte": self.buffer[0],
            }

        if method == "fail":
            raise RuntimeError("intentional plugin failure")

        raise ValueError(f"unknown method: {method}")

    def shutdown(self, context: PluginContext) -> None:
        self.shutdown_count += 1
        self.stopped = True
