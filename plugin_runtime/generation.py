"""One immutable plugin generation and its bounded reclamation sequence."""

from __future__ import annotations

import threading
import time
from enum import Enum
from typing import Any, Callable

from .calling import CallExecutor, CallLedger, now
from .config import RuntimeConfig
from .context import PluginContext
from .model import CallResult, ReclamationReport
from .resources import CallbackRegistry, HandleRegistry


class GenerationState(str, Enum):
    CREATED = "created"
    ACTIVE = "active"
    DRAINING = "draining"
    CLOSED = "closed"


class Generation:
    """A single loaded plugin instance plus all resources owned by it."""

    def __init__(
        self,
        plugin_id: str,
        generation_id: int,
        plugin: Any,
        config: RuntimeConfig,
        clock: Callable[[], float] | None = None,
    ) -> None:
        self.plugin_id = plugin_id
        self.generation_id = generation_id
        self.plugin = plugin
        self.config = config
        self._clock = clock or time.perf_counter
        self.created_at = self._clock()
        self.activated_at: float | None = None
        self.closed_at: float | None = None

        self.shutdown_event = threading.Event()
        self._admission_lock = threading.RLock()
        self._state = GenerationState.CREATED
        self.context: PluginContext | None = None

        self.handles = HandleRegistry(plugin_id, generation_id)
        self.callbacks = CallbackRegistry(plugin_id, generation_id)
        self.calls = CallLedger(plugin_id, generation_id)
        self.executor: CallExecutor | None = CallExecutor(self, config)
        self._report: ReclamationReport | None = None

    def attach_context(self, context: PluginContext) -> None:
        self.context = context

    @property
    def state(self) -> GenerationState:
        return self._state

    def activate(self) -> None:
        with self._admission_lock:
            self._state = GenerationState.ACTIVE
            self.activated_at = self._clock()
            if self.executor is not None:
                self.executor.start()

    def invoke(
        self,
        method: str,
        args: tuple[Any, ...] = (),
        kwargs: dict[str, Any] | None = None,
        *,
        queue_timeout: float | None = None,
        call_timeout: float | None = None,
    ) -> CallResult:
        assert self.executor is not None and self.context is not None
        queue_budget = (
            self.config.queue_timeout_seconds
            if queue_timeout is None
            else queue_timeout
        )
        call_budget = (
            self.config.call_timeout_seconds
            if call_timeout is None
            else call_timeout
        )
        started = now()
        request = self.submit(method, args, kwargs, queue_budget)
        return self.complete(request, call_budget, started)

    def submit(
        self,
        method: str,
        args: tuple[Any, ...],
        kwargs: dict[str, Any] | None,
        queue_timeout: float | None = None,
    ):
        """Admit and enqueue one request atomically with state transition."""
        assert self.executor is not None
        queue_budget = (
            self.config.queue_timeout_seconds
            if queue_timeout is None
            else queue_timeout
        )
        from .errors import PluginNotActiveError

        with self._admission_lock:
            if self._state != GenerationState.ACTIVE:
                raise PluginNotActiveError(
                    f"generation {self.generation_id} of {self.plugin_id!r} is {self._state.value}"
                )
            return self.executor.submit(
                method,
                args,
                dict(kwargs or {}),
                queue_budget,
            )

    def complete(
        self,
        request: Any,
        call_timeout: float | None = None,
        started: float | None = None,
    ) -> CallResult:
        assert self.context is not None
        call_budget = (
            self.config.call_timeout_seconds
            if call_timeout is None
            else call_timeout
        )
        started = started if started is not None else now()

        value = request.wait_result(call_budget)
        completed = request.completed_at or now()
        started_at = request.started_at or request.enqueued_at
        return CallResult(
            call_id=request.ticket.call_id,
            plugin_id=self.plugin_id,
            generation_id=self.generation_id,
            method=request.method,
            value=value,
            queue_wait_ms=max(0.0, (started_at - request.enqueued_at) * 1000.0),
            execution_ms=max(0.0, (completed - started_at) * 1000.0),
            total_ms=max(0.0, (completed - started) * 1000.0),
        )

    def shutdown(self, deadline: float | None = None) -> ReclamationReport:
        shutdown_started = now()
        if deadline is None:
            deadline = shutdown_started + self.config.drain_timeout_seconds

        with self._admission_lock:
            if self._state == GenerationState.CLOSED and self._report is not None:
                return self._report
            self._state = GenerationState.DRAINING
        self.shutdown_event.set()

        callback_errors, pending_callbacks = self.callbacks.cancel_all(deadline)
        workers_ok = (
            self.executor.shutdown_workers(deadline)
            if self.executor is not None
            else True
        )

        plugin_errors: list[str] = []
        if self.plugin is not None and self.context is not None:
            shutdown = getattr(self.plugin, "shutdown", None)
            if callable(shutdown):
                try:
                    shutdown(self.context)
                except Exception as exc:  # noqa: BLE001 - aggregate into report
                    plugin_errors.append(f"plugin.shutdown: {type(exc).__name__}: {exc}")

        handle_errors = self.handles.close_all()

        active_calls = self.calls.active_count()
        open_handles = self.handles.count()
        background_tasks = self.callbacks.task_count()
        active_callbacks = self.callbacks.active_execution_count()
        live_threads = (
            (self.executor.live_thread_count() if self.executor is not None else 0)
            + self.callbacks.live_thread_count()
        )
        timed_out = bool(
            not workers_ok
            or bool(pending_callbacks)
            or active_calls
            or open_handles
            or background_tasks
            or active_callbacks
            or live_threads
        )

        report = ReclamationReport(
            plugin_id=self.plugin_id,
            generation_id=self.generation_id,
            state=self._state.value,
            shutdown_seconds=now() - shutdown_started,
            active_calls_remaining=active_calls,
            open_handles_remaining=open_handles,
            background_tasks_remaining=background_tasks,
            active_callbacks_remaining=active_callbacks,
            live_managed_threads=live_threads,
            completed_calls=self.calls.completed_calls,
            failed_calls=self.calls.failed_calls,
            queue_timeouts=self.calls.queue_timeouts,
            handle_close_errors=handle_errors,
            callback_errors=callback_errors + plugin_errors,
            timed_out=timed_out,
        )
        self._report = report

        if report.residual_zero:
            report.state = GenerationState.CLOSED.value
            with self._admission_lock:
                self._state = GenerationState.CLOSED
                self.closed_at = self._clock()
            self._release_references()
        return report

    def _release_references(self) -> None:
        # Break the generation/context/executor reference cycle and drop the
        # plugin graph as soon as every ledger is zero.
        self.plugin = None
        self.context = None
        self.executor = None

    def metrics(self) -> dict[str, Any]:
        return {
            "plugin_id": self.plugin_id,
            "generation_id": self.generation_id,
            "state": self.state.value,
            "created_at": self.created_at,
            "activated_at": self.activated_at,
            "closed_at": self.closed_at,
            "active_calls": self.calls.active_count(),
            "queued_calls": self.calls.queued_count(),
            "running_calls": self.calls.running_count(),
            "completed_calls": self.calls.completed_calls,
            "failed_calls": self.calls.failed_calls,
            "queue_timeouts": self.calls.queue_timeouts,
            "open_handles": self.handles.count(),
            "background_tasks": self.callbacks.task_count(),
            "active_callback_executions": self.callbacks.active_execution_count(),
            "live_managed_threads": (
                self.executor.live_thread_count() if self.executor else 0
            )
            + self.callbacks.live_thread_count(),
            "active_call_snapshots": self.calls.snapshots(),
            "handle_snapshots": [
                snapshot.__dict__ for snapshot in self.handles.snapshots()
            ],
        }
