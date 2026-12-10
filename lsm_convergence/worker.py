"""Batched background applier with resource accounting."""

from __future__ import annotations

import time
from dataclasses import asdict, dataclass, field
from typing import Callable

from .model import ConvergencePlan, JobStatus
from .resources import ResourcePolicy, peak_rss_mib
from .storage import LSMTree


def chunked(items: list, size: int):
    for start in range(0, len(items), size):
        yield items[start : start + size]


@dataclass(slots=True)
class WorkerResult:
    status: str
    plans_seen: int = 1
    plans_completed: int = 0
    actions_total: int = 0
    actions_applied: int = 0
    actions_failed: int = 0
    batches: int = 0
    bytes_written_estimate: int = 0
    cpu_seconds: float = 0.0
    wall_seconds: float = 0.0
    cpu_fraction: float = 0.0
    peak_rss_mib: float = 0.0
    errors: list[str] = field(default_factory=list)

    def to_dict(self) -> dict[str, object]:
        return asdict(self)


class ConvergenceWorker:
    def __init__(
        self,
        tree: LSMTree,
        policy: ResourcePolicy | None = None,
        yield_hook: Callable[[], None] | None = None,
    ) -> None:
        self.tree = tree
        self.policy = policy or ResourcePolicy()
        self.policy.validate()
        self.yield_hook = yield_hook or (lambda: time.sleep(0))

    def run(
        self,
        plan: ConvergencePlan,
        bytes_written_estimate: int | None = None,
        plan_id: str | None = None,
    ) -> WorkerResult:
        cpu_start = time.process_time()
        wall_start = time.perf_counter()
        result = WorkerResult(
            status=JobStatus.RUNNING.value,
            actions_total=plan.action_count,
            bytes_written_estimate=(
                plan.action_count * 336
                if bytes_written_estimate is None
                else bytes_written_estimate
            ),
        )
        effective_plan_id = plan_id or plan.plan_id

        try:
            for batch in chunked(plan.actions, self.policy.batch_size):
                result.batches += 1
                self.policy.check_memory()
                for action in batch:
                    try:
                        self.tree.apply_convergence(action, plan_id=effective_plan_id)
                        result.actions_applied += 1
                    except Exception as error:
                        result.actions_failed += 1
                        result.errors.append(f"{action.key}: {type(error).__name__}: {error}")
                self.yield_hook()

            result.plans_completed = 1 if result.actions_failed == 0 else 0
            result.status = (
                JobStatus.COMPLETED.value
                if result.actions_failed == 0
                else JobStatus.FAILED.value
            )
        except Exception as error:
            result.status = JobStatus.FAILED.value
            result.errors.append(f"worker: {type(error).__name__}: {error}")
        finally:
            result.cpu_seconds = time.process_time() - cpu_start
            result.wall_seconds = time.perf_counter() - wall_start
            result.cpu_fraction = (
                result.cpu_seconds / result.wall_seconds if result.wall_seconds > 0 else 1.0
            )
            result.peak_rss_mib = peak_rss_mib()

        return result
