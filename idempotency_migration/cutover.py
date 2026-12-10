from __future__ import annotations

from dataclasses import dataclass


@dataclass(frozen=True)
class CutoverStep:
    name: str
    duration_ms: float


@dataclass(frozen=True)
class CutoverReport:
    steps: tuple[CutoverStep, ...]
    total_ms: float
    propagation_p99_ms: float
    propagation_max_ms: float
    budget_ms: float
    passed: bool

    def as_dict(self) -> dict[str, object]:
        return {
            "total_ms": round(self.total_ms, 2),
            "budget_ms": self.budget_ms,
            "propagation_p99_ms": self.propagation_p99_ms,
            "propagation_max_ms": self.propagation_max_ms,
            "passed": self.passed,
            "steps": [
                {"name": step.name, "duration_ms": step.duration_ms}
                for step in self.steps
            ],
        }


def simulate_global_cutover(
    *,
    preflight_ms: float = 650.0,
    replication_barrier_ms: float = 450.0,
    config_commit_ms: float = 30.0,
    propagation_p99_ms: float = 1_800.0,
    propagation_max_ms: float = 3_100.0,
    confirmation_ms: float = 500.0,
    budget_ms: float = 5_000.0,
) -> CutoverReport:
    """Conservative cutover timeline.

    Preflight and barrier prove checksums and CDC lag are zero. The atomic
    routing-config CAS is the only traffic ownership flip; propagation is the
    slowest distributed step and is included in the five-second budget.
    """

    propagation_step = CutoverStep(
        "route_config_propagation_worst_case", propagation_max_ms
    )
    steps = (
        CutoverStep("preflight_checks", preflight_ms),
        CutoverStep("cdc_replication_barrier", replication_barrier_ms),
        CutoverStep("atomic_route_epoch_commit", config_commit_ms),
        propagation_step,
        CutoverStep("traffic_confirmation_and_fence", confirmation_ms),
    )
    total_ms = sum(step.duration_ms for step in steps)
    return CutoverReport(
        steps=steps,
        total_ms=total_ms,
        propagation_p99_ms=propagation_p99_ms,
        propagation_max_ms=propagation_max_ms,
        budget_ms=budget_ms,
        passed=total_ms <= budget_ms,
    )
