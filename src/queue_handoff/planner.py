from __future__ import annotations

import math
from dataclasses import dataclass
from typing import TYPE_CHECKING

if TYPE_CHECKING:
    from .models import SimulationReport

BACKLOG_RECORDS = 1_000_000
DRAIN_DEADLINE_SECONDS = 12 * 60
MAX_SWITCH_WINDOW_SECONDS = 30.0
MIN_MIGRATION_RATE_RATIO = 0.70


@dataclass(frozen=True)
class CapacityRequirement:
    required_average_migration_rate: float
    required_baseline_rate: float
    largest_shard_backlog: float
    available_drain_seconds: float


def plan_batches(shard_count: int, batch_size: int) -> list[list[int]]:
    if shard_count <= 0 or batch_size <= 0:
        raise ValueError("shard_count and batch_size must be positive")
    return [
        list(range(start, min(start + batch_size, shard_count)))
        for start in range(0, shard_count, batch_size)
    ]


def required_average_rate(
    total_records: int = BACKLOG_RECORDS,
    deadline_seconds: float = DRAIN_DEADLINE_SECONDS,
) -> float:
    return total_records / deadline_seconds


def capacity_requirement(
    total_records: int = BACKLOG_RECORDS,
    deadline_seconds: float = DRAIN_DEADLINE_SECONDS,
    migration_ratio: float = MIN_MIGRATION_RATE_RATIO,
    shard_count: int = 16,
    largest_shard_fraction: float | None = None,
    max_switch_seconds: float = 0.0,
    processing_tail_seconds: float = 0.0,
) -> CapacityRequirement:
    if not 0 < migration_ratio <= 1:
        raise ValueError("migration_ratio must be in (0, 1]")
    if shard_count <= 0:
        raise ValueError("shard_count must be positive")
    if largest_shard_fraction is None:
        largest_shard_fraction = 1.0 / shard_count
    if not 0 < largest_shard_fraction <= 1:
        raise ValueError("largest_shard_fraction must be in (0, 1]")

    available_seconds = deadline_seconds - max_switch_seconds - processing_tail_seconds
    if available_seconds <= 0:
        raise ValueError("switch and tail budgets exceed the drain deadline")

    largest_shard_backlog = total_records * largest_shard_fraction
    required_per_shard_rate = largest_shard_backlog / available_seconds
    required_cluster_rate = required_per_shard_rate * shard_count
    required_baseline = required_cluster_rate / migration_ratio

    return CapacityRequirement(
        required_average_migration_rate=total_records / deadline_seconds,
        required_baseline_rate=required_baseline,
        largest_shard_backlog=largest_shard_backlog,
        available_drain_seconds=available_seconds,
    )


def evaluate_report(report: "SimulationReport") -> dict[str, bool]:
    config = report.config
    expected_batches = math.ceil(
        config["shard_count"] / config["batch_size"]
    )

    gates = {
        "one_million_records_observed": report.total_records
        == config["total_records"]
        == BACKLOG_RECORDS,
        "exactly_one_side_effect_per_record": report.side_effects
        == report.total_records,
        "no_lost_records": report.lost_records == 0,
        "happy_path_no_redelivery": report.redeliveries == 0
        and report.duplicate_process_calls == 0
        and report.lease_expirations == 0,
        "backlog_drained_within_12_minutes": report.drain_time_seconds
        <= DRAIN_DEADLINE_SECONDS,
        "switch_window_within_30_seconds": report.max_switch_window_seconds
        <= MAX_SWITCH_WINDOW_SECONDS,
        "migration_rate_at_least_70_percent": config["migration_rate_ratio"]
        >= MIN_MIGRATION_RATE_RATIO
        and report.configured_migration_rate_per_second
        >= MIN_MIGRATION_RATE_RATIO * config["baseline_rate_per_second"],
        "all_unacked_leases_migrated": report.leases_migrated > 0
        and report.manifest_checksums_ok,
        "all_batches_completed": len(report.batches) == expected_batches
        and all(batch.checksums_ok for batch in report.batches),
    }
    report.gates = gates
    return gates


def all_gates_passed(gates: dict[str, bool]) -> bool:
    return all(gates.values())
