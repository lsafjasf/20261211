from __future__ import annotations

from dataclasses import asdict, dataclass, field
from typing import Any


@dataclass(frozen=True)
class SimulationConfig:
    total_records: int =  1_000_000
    shard_count: int = 16
    batch_size: int = 2
    baseline_rate_per_second: float = 2_400.0
    migration_rate_ratio: float = 0.70
    dt_seconds: float = 0.01
    service_delay_seconds: float = 1.5
    lease_ttl_seconds: float = 30.0
    first_batch_at_seconds: float = 1.0
    batch_interval_seconds: float = 8.0
    seal_to_activate_seconds: float = 0.8
    route_convergence_seconds: float = 0.25
    seed: int = 20261211

    def validate(self) -> None:
        if self.total_records <= 0:
            raise ValueError("total_records must be positive")
        if self.shard_count <= 0:
            raise ValueError("shard_count must be positive")
        if self.batch_size <= 0 or self.batch_size > self.shard_count:
            raise ValueError("batch_size must be within shard count")
        if not 0 < self.migration_rate_ratio <= 1:
            raise ValueError("migration_rate_ratio must be in (0, 1]")
        if self.baseline_rate_per_second <= 0 or self.dt_seconds <= 0:
            raise ValueError("rate and dt must be positive")

    @property
    def ticks_per_second(self) -> int:
        return round(1.0 / self.dt_seconds)

    def ticks(self, seconds: float) -> int:
        return round(seconds / self.dt_seconds)

    @property
    def migration_rate_per_second(self) -> float:
        return self.baseline_rate_per_second * self.migration_rate_ratio

    @property
    def rate_per_shard_per_second(self) -> float:
        return self.migration_rate_per_second / self.shard_count

    def to_dict(self) -> dict[str, Any]:
        return asdict(self)


@dataclass(frozen=True)
class Lease:
    seq: int
    token: str
    consumer_id: str
    issued_tick: int
    expires_tick: int
    attempt: int = 1
    migrated: bool = False

    def as_dict(self) -> dict[str, Any]:
        return asdict(self)


@dataclass(frozen=True)
class HandoffManifest:
    queue_name: str
    shard: int
    old_epoch: int
    new_epoch: int
    log_digest: str
    log_start: int
    log_end: int
    next_seq: int
    ack_cursor: int
    ack_gaps: tuple[int, ...]
    requeued: tuple[tuple[int, int], ...]
    producer_dedup: tuple[tuple[str, int], ...]
    leases: tuple[Lease, ...]
    created_tick: int
    checksum: str

    def canonical_payload(self) -> dict[str, Any]:
        return {
            "queue_name": self.queue_name,
            "shard": self.shard,
            "old_epoch": self.old_epoch,
            "new_epoch": self.new_epoch,
            "log_digest": self.log_digest,
            "log_start": self.log_start,
            "log_end": self.log_end,
            "next_seq": self.next_seq,
            "ack_cursor": self.ack_cursor,
            "ack_gaps": list(self.ack_gaps),
            "requeued": [list(item) for item in self.requeued],
            "producer_dedup": [list(item) for item in self.producer_dedup],
            "leases": [lease.as_dict() for lease in self.leases],
            "created_tick": self.created_tick,
        }


@dataclass
class BatchReport:
    batch_id: int
    shard_ids: list[int]
    seal_tick: int
    activate_tick: int
    route_ready_tick: int
    window_seconds: float
    activation_seconds: float
    leases_migrated: int
    checksums_ok: bool

    def to_dict(self) -> dict[str, Any]:
        return asdict(self)


@dataclass
class SimulationReport:
    config: dict[str, Any]
    drain_time_seconds: float
    max_switch_window_seconds: float
    max_activation_seconds: float
    configured_migration_rate_per_second: float
    observed_records_per_second: float
    total_records: int
    side_effects: int
    duplicate_process_calls: int
    lease_expirations: int
    redeliveries: int
    lost_records: int
    leases_migrated: int
    manifest_checksums_ok: bool
    batches: list[BatchReport] = field(default_factory=list)
    gates: dict[str, bool] = field(default_factory=dict)

    def to_dict(self) -> dict[str, Any]:
        return {
            "config": self.config,
            "drain_time_seconds": self.drain_time_seconds,
            "max_switch_window_seconds": self.max_switch_window_seconds,
            "max_activation_seconds": self.max_activation_seconds,
            "configured_migration_rate_per_second": self.configured_migration_rate_per_second,
            "observed_records_per_second": self.observed_records_per_second,
            "total_records": self.total_records,
            "side_effects": self.side_effects,
            "duplicate_process_calls": self.duplicate_process_calls,
            "lease_expirations": self.lease_expirations,
            "redeliveries": self.redeliveries,
            "lost_records": self.lost_records,
            "leases_migrated": self.leases_migrated,
            "manifest_checksums_ok": self.manifest_checksums_ok,
            "batches": [batch.to_dict() for batch in self.batches],
            "gates": self.gates,
        }
