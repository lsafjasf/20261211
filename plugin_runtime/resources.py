"""Tracked resource handles and generation-scoped background callbacks."""

from __future__ import annotations

import threading
import uuid
from contextlib import contextmanager
from dataclasses import dataclass
from itertools import count
from typing import Any, Callable, Iterator


HandleCloser = Callable[[Any], None]
BackgroundTarget = Callable[..., Any]


@dataclass(slots=True)
class HandleSnapshot:
    handle_id: str
    name: str
    closed: bool
    close_error: str | None = None


class TrackedHandle:
    """A resource handle owned by one plugin generation.

    Closing is idempotent.  The owning registry removes the handle only after
    the close attempt has finished, so a failed closer is still reported in
    the reclamation report rather than silently remaining in the ledger.
    """

    def __init__(
        self,
        registry: "HandleRegistry",
        handle_id: str,
        name: str,
        resource: Any,
        closer: HandleCloser | None,
    ) -> None:
        self._registry = registry
        self.handle_id = handle_id
        self.name = name
        self.resource = resource
        self._closer = closer
        self._lock = threading.Lock()
        self._closed = False
        self.close_error: str | None = None

    @property
    def closed(self) -> bool:
        with self._lock:
            return self._closed

    def close(self) -> None:
        with self._lock:
            if self._closed:
                return
            self._closed = True
            try:
                if self._closer is not None:
                    self._closer(self.resource)
                elif self.resource is not None and hasattr(self.resource, "close"):
                    close = self.resource.close
                    if callable(close):
                        close()
            except BaseException as exc:  # noqa: BLE001 - reported by ledger
                self.close_error = f"{type(exc).__name__}: {exc}"
                raise
            finally:
                self._registry._remove(self.handle_id)

    def snapshot(self) -> HandleSnapshot:
        with self._lock:
            return HandleSnapshot(
                handle_id=self.handle_id,
                name=self.name,
                closed=self._closed,
                close_error=self.close_error,
            )

    def __enter__(self) -> "TrackedHandle":
        return self

    def __exit__(self, exc_type: object, exc: object, traceback: object) -> None:
        self.close()


class HandleRegistry:
    """Strong ledger of open handles for a single generation."""

    def __init__(self, plugin_id: str, generation_id: int) -> None:
        self.plugin_id = plugin_id
        self.generation_id = generation_id
        self._handles: dict[str, TrackedHandle] = {}
        self._lock = threading.RLock()
        self._sequence = count(1)

    def open(
        self,
        name: str,
        resource: Any = None,
        closer: HandleCloser | None = None,
    ) -> TrackedHandle:
        handle_id = (
            f"{self.plugin_id}-g{self.generation_id}-h{next(self._sequence)}"
        )
        handle = TrackedHandle(self, handle_id, name, resource, closer)
        with self._lock:
            self._handles[handle_id] = handle
        return handle

    def _remove(self, handle_id: str) -> None:
        with self._lock:
            self._handles.pop(handle_id, None)

    def count(self) -> int:
        with self._lock:
            return len(self._handles)

    def snapshots(self) -> list[HandleSnapshot]:
        with self._lock:
            return [handle.snapshot() for handle in self._handles.values()]

    def close_all(self) -> list[str]:
        """Close every still-open handle and return textual close errors."""
        errors: list[str] = []
        with self._lock:
            handles = list(self._handles.values())
        for handle in handles:
            try:
                handle.close()
            except Exception as exc:  # noqa: BLE001 - aggregate for report
                errors.append(f"{handle.name}: {type(exc).__name__}: {exc}")
        return errors


class BackgroundTask:
    """A managed long-running worker or recurring callback thread."""

    def __init__(
        self,
        registry: "CallbackRegistry",
        task_id: str,
        name: str,
        target: BackgroundTarget,
        interval: float | None,
        args: tuple[Any, ...],
        kwargs: dict[str, Any],
    ) -> None:
        self.registry = registry
        self.task_id = task_id
        self.name = name
        self.target = target
        self.interval = interval
        self.args = args
        self.kwargs = kwargs
        self.stop_event = threading.Event()
        self.thread: threading.Thread | None = None
        self.invocations = 0
        self.error: str | None = None
        self.started_at = 0.0
        self.finished_at: float | None = None

    def start(self) -> "BackgroundTask":
        if self.interval is None:
            self.thread = threading.Thread(
                target=self._run_long,
                name=f"plugin-bg-{self.name}-{self.task_id[-8:]}",
                daemon=True,
            )
        else:
            self.thread = threading.Thread(
                target=self._run_interval,
                name=f"plugin-cb-{self.name}-{self.task_id[-8:]}",
                daemon=True,
            )
        self.thread.start()
        return self

    def _run_long(self) -> None:
        with self.registry.execution(self):
            try:
                self.target(self.stop_event, *self.args, **self.kwargs)
            except BaseException as exc:  # noqa: BLE001 - keep ledger alive
                self.error = f"{type(exc).__name__}: {exc}"
            finally:
                self.finished_at = _now()

    def _run_interval(self) -> None:
        assert self.interval is not None
        while not self.stop_event.is_set():
            if self.stop_event.wait(self.interval):
                break
            with self.registry.execution(self):
                self.invocations += 1
                try:
                    self.target(self.stop_event, *self.args, **self.kwargs)
                except BaseException as exc:  # noqa: BLE001 - report and continue
                    self.error = f"{type(exc).__name__}: {exc}"

    def request_stop(self) -> None:
        self.stop_event.set()

    def join(self, timeout: float | None) -> bool:
        if self.thread is None:
            return True
        self.thread.join(timeout)
        return not self.thread.is_alive()

    @property
    def alive(self) -> bool:
        return self.thread is not None and self.thread.is_alive()


class CallbackRegistry:
    """Ledger and bounded cancellation point for background callbacks."""

    def __init__(self, plugin_id: str, generation_id: int) -> None:
        self.plugin_id = plugin_id
        self.generation_id = generation_id
        self._tasks: dict[str, BackgroundTask] = {}
        self._condition = threading.Condition()
        self._active_executions = 0

    def start(
        self,
        name: str,
        target: BackgroundTarget,
        *,
        interval: float | None = None,
        args: tuple[Any, ...] = (),
        kwargs: dict[str, Any] | None = None,
    ) -> BackgroundTask:
        task_id = f"bg-{uuid.uuid4().hex}"
        task = BackgroundTask(
            self,
            task_id,
            name,
            target,
            interval,
            args,
            dict(kwargs or {}),
        )
        with self._condition:
            self._tasks[task_id] = task
        task.start()
        return task

    @contextmanager
    def execution(self, task: BackgroundTask) -> Iterator[None]:
        with self._condition:
            self._active_executions += 1
        try:
            yield
        finally:
            with self._condition:
                self._active_executions -= 1
                self._condition.notify_all()

    def task_count(self) -> int:
        with self._condition:
            return len(self._tasks)

    def active_execution_count(self) -> int:
        with self._condition:
            return self._active_executions

    def live_thread_count(self) -> int:
        with self._condition:
            return sum(task.alive for task in self._tasks.values())

    def cancel_all(self, deadline: float) -> tuple[list[str], list[str]]:
        """Signal and join all tasks by an absolute monotonic deadline.

        Returns ``(errors, pending_task_ids)``.  Finished tasks are removed from
        the ledger; a task still alive at the deadline remains tracked.
        """
        errors: list[str] = []
        pending: list[str] = []
        with self._condition:
            tasks = list(self._tasks.values())
        for task in tasks:
            task.request_stop()
        for task in tasks:
            remaining = max(0.0, deadline - _now())
            if not task.join(remaining):
                pending.append(task.task_id)
                errors.append(
                    f"background task {task.name!r} did not stop within budget"
                )
            else:
                with self._condition:
                    self._tasks.pop(task.task_id, None)
            if task.error is not None:
                errors.append(f"background task {task.name!r}: {task.error}")
        return errors, pending


def _now() -> float:
    import time

    return time.perf_counter()
