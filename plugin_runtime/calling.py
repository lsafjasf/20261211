"""Generation-private call tickets, bounded queue, and worker pool."""

from __future__ import annotations

import threading
import time
import uuid
from dataclasses import dataclass
from queue import Full, Queue
from typing import Any

from .config import RuntimeConfig
from .errors import CallQueueTimeoutError, CallTimeoutError


def now() -> float:
    return time.perf_counter()


@dataclass(slots=True)
class CallTicket:
    call_id: str
    generation_id: int
    method: str
    enqueued_at: float
    state: str = "queued"
    started_at: float | None = None
    finished_at: float | None = None
    error: str | None = None


class CallLedger:
    """Active queued/running calls plus process-wide per-generation counters."""

    def __init__(self, plugin_id: str, generation_id: int) -> None:
        self.plugin_id = plugin_id
        self.generation_id = generation_id
        self._active: dict[str, CallTicket] = {}
        self._condition = threading.Condition()
        self.total_calls = 0
        self.completed_calls = 0
        self.failed_calls = 0
        self.queue_timeouts = 0

    def begin(self, method: str) -> CallTicket:
        ticket = CallTicket(
            call_id=f"call-{uuid.uuid4().hex}",
            generation_id=self.generation_id,
            method=method,
            enqueued_at=now(),
        )
        with self._condition:
            self._active[ticket.call_id] = ticket
            self.total_calls += 1
        return ticket

    def mark_running(self, ticket: CallTicket) -> None:
        with self._condition:
            ticket.state = "running"
            ticket.started_at = now()
            self._condition.notify_all()

    def finish(self, ticket: CallTicket, state: str, error: str | None = None) -> None:
        with self._condition:
            self._active.pop(ticket.call_id, None)
            ticket.state = state
            ticket.finished_at = now()
            ticket.error = error
            if state == "succeeded":
                self.completed_calls += 1
            elif state == "queue_timeout":
                self.queue_timeouts += 1
                self.failed_calls += 1
            elif state == "failed":
                self.failed_calls += 1
            self._condition.notify_all()

    def active_count(self) -> int:
        with self._condition:
            return len(self._active)

    def queued_count(self) -> int:
        with self._condition:
            return sum(ticket.state == "queued" for ticket in self._active.values())

    def running_count(self) -> int:
        with self._condition:
            return sum(ticket.state == "running" for ticket in self._active.values())

    def wait_drained(self, deadline: float) -> bool:
        with self._condition:
            while self._active:
                remaining = deadline - now()
                if remaining <= 0:
                    return False
                self._condition.wait(min(0.02, remaining))
            return True

    def snapshots(self) -> list[dict[str, Any]]:
        with self._condition:
            return [
                {
                    "call_id": ticket.call_id,
                    "method": ticket.method,
                    "state": ticket.state,
                    "age_ms": (now() - ticket.enqueued_at) * 1000,
                }
                for ticket in self._active.values()
            ]


class CallRequest:
    """One request whose ticket and queue never leave its generation."""

    def __init__(
        self,
        ticket: CallTicket,
        method: str,
        args: tuple[Any, ...],
        kwargs: dict[str, Any],
        queue_timeout: float,
    ) -> None:
        self.ticket = ticket
        self.method = method
        self.args = args
        self.kwargs = kwargs
        self.enqueued_at = ticket.enqueued_at
        self.queue_deadline = ticket.enqueued_at + queue_timeout
        self.started_at: float | None = None
        self.completed_at: float | None = None
        self._event = threading.Event()
        self.value: Any = None
        self.error: BaseException | None = None

    def set_result(self, value: Any) -> None:
        self.value = value
        self.completed_at = now()
        self._event.set()

    def set_exception(self, error: BaseException) -> None:
        self.error = error
        self.completed_at = now()
        self._event.set()

    def wait_result(self, timeout: float) -> Any:
        if not self._event.wait(timeout):
            raise CallTimeoutError(
                f"call {self.ticket.call_id} ({self.method!r}) timed out after {timeout:.3f}s"
            )
        if self.error is not None:
            raise self.error
        return self.value


class CallExecutor:
    """Bounded FIFO queue and worker threads private to a generation."""

    def __init__(self, generation: "Any", config: RuntimeConfig) -> None:
        self.generation = generation
        self.config = config
        self._queue: Queue[CallRequest | None] = Queue(maxsize=config.queue_capacity)
        self._workers: list[threading.Thread] = []
        self._started = False

    def start(self) -> None:
        if self._started:
            return
        self._started = True
        generation_id = self.generation.generation_id
        for index in range(self.config.call_workers):
            worker = threading.Thread(
                target=self._run_worker,
                args=(index,),
                name=f"plugin-g{generation_id}-call-{index}",
                daemon=True,
            )
            worker.start()
            self._workers.append(worker)

    def submit(
        self,
        method: str,
        args: tuple[Any, ...],
        kwargs: dict[str, Any],
        queue_timeout: float,
    ) -> CallRequest:
        ledger: CallLedger = self.generation.calls
        ticket = ledger.begin(method)
        request = CallRequest(ticket, method, args, kwargs, queue_timeout)
        try:
            self._queue.put(request, timeout=queue_timeout)
        except Full as exc:
            ledger.finish(ticket, "queue_timeout", "call queue capacity is full")
            raise CallQueueTimeoutError(
                f"call {ticket.call_id} could not enter queue within {queue_timeout:.3f}s"
            ) from exc
        return request

    def _run_worker(self, index: int) -> None:
        while True:
            request = self._queue.get()
            try:
                if request is None:
                    return
                self._process(request)
            finally:
                self._queue.task_done()

    def _process(self, request: CallRequest) -> None:
        ledger = self.generation.calls
        if now() >= request.queue_deadline:
            error = CallQueueTimeoutError(
                f"call {request.ticket.call_id} waited beyond its {self.config.queue_timeout_seconds:.3f}s queue budget"
            )
            request.set_exception(error)
            ledger.finish(request.ticket, "queue_timeout", str(error))
            return

        request.started_at = now()
        ledger.mark_running(request.ticket)
        try:
            value = self.generation.plugin.invoke(
                request.method,
                request.args,
                request.kwargs,
                self.generation.context,
            )
        except BaseException as exc:  # noqa: BLE001 - propagate to caller
            request.set_exception(exc)
            ledger.finish(request.ticket, "failed", f"{type(exc).__name__}: {exc}")
        else:
            request.set_result(value)
            ledger.finish(request.ticket, "succeeded")

    def shutdown_workers(self, deadline: float) -> bool:
        """Drain accepted calls, then stop all worker threads."""
        drained = self.generation.calls.wait_drained(deadline)
        for _ in self._workers:
            remaining = max(0.0, deadline - now())
            try:
                self._queue.put_nowait(None)
            except Full:
                self._queue.put(None, timeout=remaining)
        all_stopped = True
        for worker in self._workers:
            remaining = max(0.0, deadline - now())
            worker.join(min(self.config.worker_join_timeout_seconds, remaining))
            if worker.is_alive():
                all_stopped = False
        return drained and all_stopped

    def live_thread_count(self) -> int:
        return sum(worker.is_alive() for worker in self._workers)
