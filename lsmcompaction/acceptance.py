"""Acceptance checks for cancellable compaction retirement."""

from __future__ import annotations

from dataclasses import dataclass


@dataclass(frozen=True, slots=True)
class AcceptanceInputs:
    active_read_errors: int
    resource_release_seconds: float
    half_product_residue: int
    throughput_ratio: float
    disk_growth_ratio: float


@dataclass(frozen=True, slots=True)
class AcceptanceReport:
    checks: dict[str, bool]
    passed: bool

    def as_dict(self) -> dict[str, object]:
        return {"passed": self.passed, "checks": dict(self.checks)}


def evaluate_acceptance(inputs: AcceptanceInputs) -> AcceptanceReport:
    checks = {
        "active_read_errors_zero": inputs.active_read_errors == 0,
        "resources_released_within_5s": (
            0.0 <= inputs.resource_release_seconds <= 5.0
        ),
        "half_product_residue_zero": inputs.half_product_residue == 0,
        "throughput_loss_within_15pct": inputs.throughput_ratio >= 0.85,
        "disk_growth_within_10pct": inputs.disk_growth_ratio <= 0.10,
    }
    return AcceptanceReport(checks=checks, passed=all(checks.values()))
