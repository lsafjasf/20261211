"""Deterministic queue-owner batch handoff simulation and SLO gates."""

from .ledger import IdempotencyLedger, ProcessOutcome
from .models import BatchReport, SimulationConfig, SimulationReport
from .planner import (
    all_gates_passed,
    capacity_requirement,
    evaluate_report,
    plan_batches,
)
from .protocol import (
    AckError,
    FencedError,
    HandoffCoordinator,
    HandoffManifest,
    Lease,
    ManifestChecksumError,
    ShardState,
)
from .simulation import run_backlog_migration

__all__ = [
    "AckError",
    "BatchReport",
    "FencedError",
    "HandoffCoordinator",
    "HandoffManifest",
    "IdempotencyLedger",
    "Lease",
    "ManifestChecksumError",
    "ProcessOutcome",
    "ShardState",
    "SimulationConfig",
    "SimulationReport",
    "all_gates_passed",
    "capacity_requirement",
    "evaluate_report",
    "plan_batches",
    "run_backlog_migration",
]
