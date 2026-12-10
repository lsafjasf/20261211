"""Delayed background scheduling for local convergence plans."""

from __future__ import annotations

import time
from dataclasses import dataclass
from typing import Callable

from .model import ConvergencePlan, JobStatus
from .worker import ConvergenceWorker, WorkerResult


@dataclass(slots=True)
class ScheduledPlan:
    plan: ConvergencePlan
    due_at: float
    status: str = JobStatus.WAITING.value
    result: WorkerResult | None = None


class BackgroundConvergenceScheduler:
    def __init__(
        self,
        worker: ConvergenceWorker,
        clock: Callable[[], float] = time.time,
    ) -> None:
        self.worker = worker
        self.clock = clock
        self.jobs: list[ScheduledPlan] = []

    def schedule(self, plan: ConvergencePlan) -> ScheduledPlan:
        job = ScheduledPlan(plan=plan, due_at=plan.created_at + plan.delay_seconds)
        self.jobs.append(job)
        return job

    def run_due(
        self,
        job: ScheduledPlan,
        now: float | None = None,
        bytes_written_estimate: int | None = None,
    ) -> WorkerResult | None:
        current = self.clock() if now is None else now
        if current < job.due_at:
            job.status = JobStatus.WAITING.value
            return None
        job.status = JobStatus.RUNNING.value
        job.result = self.worker.run(
            job.plan,
            bytes_written_estimate=bytes_written_estimate,
            plan_id=job.plan.plan_id,
        )
        job.status = job.result.status
        return job.result

    def run_due_jobs(self, now: float | None = None) -> list[WorkerResult]:
        results: list[WorkerResult] = []
        for job in self.jobs:
            result = self.run_due(job, now=now)
            if result is not None:
                results.append(result)
        return results
