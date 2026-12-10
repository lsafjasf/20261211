from __future__ import annotations

import logging
import threading
import time
from collections.abc import Callable, Iterable
from dataclasses import dataclass
from pathlib import Path
from typing import TypeAlias

from .ledger import LeaseLedger
from .models import DispatchOutcome, TaskLease, TaskSpec


LOGGER = logging.getLogger(__name__)
LeaseSink: TypeAlias = Callable[[TaskLease], None]


@dataclass(frozen=True, slots=True)
class SchedulerConfig:
    cluster_id: str
    batch_size: int = 512
    poll_interval_seconds: float = 0.1
    dispatchers: int = 1
    max_cpus: int = 2

    def validate(self) -> None:
        if not self.cluster_id:
            raise ValueError("cluster_id must not be empty")
        if not 1 <= self.batch_size <= 4096:
            raise ValueError("batch_size must be within 1..4096")
        if not 0.01 <= self.poll_interval_seconds <= 1.0:
            raise ValueError("poll_interval_seconds must be within 0.01..1.0")
        if not 1 <= self.dispatchers <= 4:
            raise ValueError("dispatchers must be within 1..4")
        if not 1 <= self.max_cpus <= 4:
            raise ValueError("max_cpus must be within 1..4")


class LeaseScheduler:
    def __init__(
        self,
        db_path: str | Path,
        *,
        cluster_id: str,
        sink: LeaseSink | None = None,
        batch_size: int = 512,
        poll_interval_seconds: float = 0.1,
        ledger: LeaseLedger | None = None,
    ) -> None:
        self.config = SchedulerConfig(
            cluster_id=cluster_id,
            batch_size=batch_size,
            poll_interval_seconds=poll_interval_seconds,
        )
        self.config.validate()
        self.ledger = ledger or LeaseLedger(db_path)
        self.sink = sink or _discard

    def submit(
        self,
        task_id: str,
        *,
        window_start: float,
        window_end: float,
        idempotency_key: str | None = None,
        payload: str = "",
        now: float | None = None,
    ) -> bool:
        spec = TaskSpec(
            task_id=task_id,
            window_start=window_start,
            window_end=window_end,
            idempotency_key=idempotency_key,
            payload=payload,
        )
        return self.ledger.submit(spec, now=now)

    def submit_many(
        self,
        specs: Iterable[TaskSpec],
        *,
        now: float | None = None,
    ) -> int:
        return self.ledger.submit_many(specs, now=now)

    def dispatch_once(
        self,
        *,
        now: float | None = None,
        limit: int | None = None,
    ) -> DispatchOutcome:
        observed_at = time.time() if now is None else now
        missed = self.ledger.expire_missed(now=observed_at)
        leases = self.ledger.claim_due(
            cluster_id=self.config.cluster_id,
            now=observed_at,
            limit=limit or self.config.batch_size,
        )

        failed = 0
        for lease in leases:
            try:
                self.sink(lease)
            except Exception as exc:
                failed += 1
                LOGGER.exception(
                    "dispatch failed for idempotency_key=%s",
                    lease.idempotency_key,
                )
                self.ledger.record_error(lease, f"{type(exc).__name__}: {exc}")

        latest = max((lease.lateness_seconds for lease in leases), default=0.0)
        return DispatchOutcome(
            leases=tuple(leases),
            missed=missed,
            failed=failed,
            max_lateness_seconds=latest,
        )

    def drain(
        self,
        *,
        timeout_seconds: float = 600.0,
        stop_event: threading.Event | None = None,
    ) -> int:
        deadline = time.monotonic() + timeout_seconds
        dispatched = 0
        while time.monotonic() < deadline:
            if stop_event is not None and stop_event.is_set():
                break
            outcome = self.dispatch_once()
            dispatched += len(outcome.leases)
            if not outcome.leases:
                if self.ledger.count_ready(now=time.time()) == 0:
                    break
                _sleep_for_work(self, self.config.poll_interval_seconds)
        return dispatched

    def run(
        self,
        *,
        stop_event: threading.Event | None = None,
        dispatchers: int = 1,
    ) -> None:
        if not 1 <= dispatchers <= 4:
            raise ValueError("dispatchers must be within 1..4")
        stop = stop_event or threading.Event()
        threads = [
            threading.Thread(
                target=self._run_worker,
                name=f"{self.config.cluster_id}-dispatcher-{index}",
                args=(stop,),
                daemon=True,
            )
            for index in range(dispatchers)
        ]
        for thread in threads:
            thread.start()
        try:
            while not stop.wait(self.config.poll_interval_seconds):
                pass
        finally:
            stop.set()
            for thread in threads:
                thread.join()

    def _run_worker(self, stop: threading.Event) -> None:
        while not stop.is_set():
            try:
                outcome = self.dispatch_once()
                if outcome.leases:
                    continue
                if self.ledger.count_ready(now=time.time()) == 0:
                    stop.wait(self.config.poll_interval_seconds)
                else:
                    _sleep_for_work(self, self.config.poll_interval_seconds)
            except Exception:
                LOGGER.exception("scheduler loop failed; retrying")
                stop.wait(self.config.poll_interval_seconds)


def _discard(_: TaskLease) -> None:
    return None


def _sleep_for_work(scheduler: LeaseScheduler, poll_interval: float) -> None:
    now = time.time()
    next_start = scheduler.ledger.next_window_start()
    delay = poll_interval if next_start is None else next_start - now
    time.sleep(max(0.01, min(poll_interval, delay)))
