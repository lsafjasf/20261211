from __future__ import annotations

import hashlib
from dataclasses import dataclass, field

from .model import IdempotencyRecord
from .store import ClusterStore


PENDING = "PENDING"
COPYING = "COPYING"
SYNCING = "SYNCING"
VERIFYING = "VERIFYING"
CUTOVER = "CUTOVER"
DRAINING = "DRAINING"
RELEASED = "RELEASED"
POST_COPY_STATES = {SYNCING, VERIFYING, CUTOVER, DRAINING}
ADMITTED_STATES = {COPYING, *POST_COPY_STATES}


@dataclass(frozen=True)
class MigrationConfig:
    total_keys: int = 100_000_000
    shard_count: int = 1_000
    baseline_bytes_per_key: int = 1_200
    overhead_bytes_per_key: int = 154
    sustainable_copy_rate_keys_per_s: int = 70_000
    retry_overhead_ratio: float = 0.03
    tick_seconds: float = 1.0
    max_copying_shards: int = 128
    storage_budget_ratio: float = 0.20
    sync_seconds: float = 4.0
    verify_seconds: float = 2.0
    cutover_seconds: float = 0.25
    drain_seconds: float = 6.0
    time_budget_seconds: float = 1_800.0

    @property
    def effective_rate(self) -> int:
        return int(
            self.sustainable_copy_rate_keys_per_s
            * (1.0 - self.retry_overhead_ratio)
        )

    @property
    def keys_per_shard(self) -> int:
        return self.total_keys // self.shard_count

    @property
    def new_bytes_per_key(self) -> int:
        return self.baseline_bytes_per_key + self.overhead_bytes_per_key

    @property
    def baseline_bytes(self) -> int:
        return self.total_keys * self.baseline_bytes_per_key

    @property
    def storage_budget_bytes(self) -> int:
        return int(self.baseline_bytes * self.storage_budget_ratio)


@dataclass
class ShardState:
    shard_id: int
    keys: int
    state: str = PENDING
    copied_keys: int = 0
    phase_remaining: float = 0.0
    cutover_count: int = 0
    verify_failures: int = 0


@dataclass
class MigrationReport:
    config: MigrationConfig
    elapsed_seconds: float
    copied_keys: int
    average_throughput_keys_per_s: float
    peak_total_bytes: int
    peak_extra_storage_ratio: float
    peak_dual_shards: int
    shards_released: int
    checksum_mismatches: int
    shard_cutovers: int
    max_shard_cutover_seconds: float
    time_within_budget: bool
    storage_within_budget: bool

    def as_dict(self) -> dict[str, object]:
        return {
            "elapsed_seconds": round(self.elapsed_seconds, 2),
            "elapsed_minutes": round(self.elapsed_seconds / 60, 2),
            "copied_keys": self.copied_keys,
            "average_throughput_keys_per_s": round(
                self.average_throughput_keys_per_s, 1
            ),
            "required_average_throughput_keys_per_s": round(
                self.config.total_keys / self.config.time_budget_seconds, 1
            ),
            "peak_total_bytes_gib": round(self.peak_total_bytes / 1024**3, 2),
            "peak_extra_storage_ratio": round(
                self.peak_extra_storage_ratio, 4
            ),
            "storage_budget_ratio": self.config.storage_budget_ratio,
            "peak_dual_shards": self.peak_dual_shards,
            "shards_released": self.shards_released,
            "checksum_mismatches": self.checksum_mismatches,
            "shard_cutovers": self.shard_cutovers,
            "max_shard_cutover_seconds": self.max_shard_cutover_seconds,
            "time_within_budget": self.time_within_budget,
            "storage_within_budget": self.storage_within_budget,
        }


def shard_for_fingerprint(fingerprint: str, shard_count: int) -> int:
    digest = hashlib.sha256(fingerprint.encode("utf-8")).digest()
    return int.from_bytes(digest[:8], "big") % shard_count


def copy_record_to_target(
    source: ClusterStore,
    target: ClusterStore,
    fingerprint: str,
    *,
    epoch: int = 1,
) -> IdempotencyRecord | None:
    record = source.get(fingerprint)
    if record is None:
        return None
    migrated = IdempotencyRecord(**{**record.__dict__, "migration_epoch": epoch})
    target.upsert(migrated)
    return migrated


def replicate_record(
    source: ClusterStore,
    target: ClusterStore,
    fingerprint: str,
) -> IdempotencyRecord | None:
    return copy_record_to_target(source, target, fingerprint, epoch=1)


def _shard_total_bytes(shards: list[ShardState], config: MigrationConfig) -> int:
    total = 0
    post_copy = POST_COPY_STATES
    for shard in shards:
        if shard.state != RELEASED:
            total += shard.keys * config.baseline_bytes_per_key
        if shard.state == RELEASED:
            total += shard.keys * config.new_bytes_per_key
        elif shard.state == COPYING:
            total += shard.copied_keys * config.new_bytes_per_key
        elif shard.state in post_copy:
            total += shard.keys * config.new_bytes_per_key
    return total


def _committed_total_bytes(
    shards: list[ShardState], config: MigrationConfig
) -> int:
    """Worst-case footprint after every admitted copy reaches full size."""

    total = 0
    admitted_states = ADMITTED_STATES
    for shard in shards:
        if shard.state != RELEASED:
            total += shard.keys * config.baseline_bytes_per_key
        if shard.state == RELEASED:
            total += shard.keys * config.new_bytes_per_key
        elif shard.state in admitted_states:
            total += shard.keys * config.new_bytes_per_key
    return total


def simulate_shard_wave(
    config: MigrationConfig | None = None,
    *,
    verify_failure_shards: set[int] | None = None,
) -> MigrationReport:
    """Run a deterministic virtual-time shard-wave migration.

    Each shard follows copy -> CDC sync -> checksum verify -> atomic shard
    cutover -> old-source drain/reclaim. Admission is gated by the strict
    total-footprint budget, so both clusters' copies are counted while a shard
    is in flight.
    """

    migration_config = config or MigrationConfig()
    failures = verify_failure_shards or set()
    shards = [
        ShardState(shard_id=shard_id, keys=migration_config.keys_per_shard)
        for shard_id in range(migration_config.shard_count)
    ]

    elapsed = 0.0
    peak_total_bytes = migration_config.baseline_bytes
    peak_extra_ratio = 0.0
    peak_dual_shards = 0
    checksum_mismatches = 0
    shard_cutovers = 0
    max_cutover_seconds = 0.0
    tick = migration_config.tick_seconds
    post_copy_states = POST_COPY_STATES

    while any(shard.state != RELEASED for shard in shards):
        projected_total = _committed_total_bytes(shards, migration_config)
        copying_count = sum(shard.state == COPYING for shard in shards)

        for shard in shards:
            if shard.state != PENDING:
                continue
            if copying_count >= migration_config.max_copying_shards:
                break
            candidate_projected_total = (
                projected_total + shard.keys * migration_config.new_bytes_per_key
            )
            projected_extra = (
                candidate_projected_total - migration_config.baseline_bytes
            )
            if projected_extra > migration_config.storage_budget_bytes:
                continue
            shard.state = COPYING
            shard.phase_remaining = tick
            copying_count += 1
            projected_total = candidate_projected_total

        copying_shards = [shard for shard in shards if shard.state == COPYING]
        copy_capacity = int(migration_config.effective_rate * tick)
        if copying_shards and copy_capacity > 0:
            base_share = copy_capacity // len(copying_shards)
            remainder = copy_capacity % len(copying_shards)
            for index, shard in enumerate(copying_shards):
                share = base_share + (1 if index < remainder else 0)
                progress = min(shard.keys - shard.copied_keys, share)
                shard.copied_keys += progress
                if shard.copied_keys >= shard.keys:
                    shard.copied_keys = shard.keys
                    shard.state = SYNCING
                    shard.phase_remaining = migration_config.sync_seconds

        for shard in shards:
            if shard.state not in post_copy_states:
                continue
            shard.phase_remaining -= tick
            if shard.phase_remaining > 0:
                continue

            if shard.state == SYNCING:
                shard.state = VERIFYING
                shard.phase_remaining = migration_config.verify_seconds
            elif shard.state == VERIFYING:
                if shard.shard_id in failures:
                    checksum_mismatches += 1
                    shard.verify_failures += 1
                    shard.state = SYNCING
                    shard.phase_remaining = migration_config.sync_seconds
                else:
                    shard.state = CUTOVER
                    shard.phase_remaining = migration_config.cutover_seconds
            elif shard.state == CUTOVER:
                shard.state = DRAINING
                shard.phase_remaining = migration_config.drain_seconds
                shard.cutover_count += 1
                shard_cutovers += 1
                max_cutover_seconds = max(
                    max_cutover_seconds, migration_config.cutover_seconds
                )
            elif shard.state == DRAINING:
                shard.state = RELEASED

        elapsed += tick
        current_total = _shard_total_bytes(shards, migration_config)
        peak_total_bytes = max(peak_total_bytes, current_total)
        current_extra_ratio = (
            current_total - migration_config.baseline_bytes
        ) / migration_config.baseline_bytes
        peak_extra_ratio = max(peak_extra_ratio, current_extra_ratio)
        current_dual = sum(
            shard.state in {COPYING, *post_copy_states} for shard in shards
        )
        peak_dual_shards = max(peak_dual_shards, current_dual)

    copied_keys = sum(shard.copied_keys for shard in shards)
    released = sum(shard.state == RELEASED for shard in shards)
    return MigrationReport(
        config=migration_config,
        elapsed_seconds=elapsed,
        copied_keys=copied_keys,
        average_throughput_keys_per_s=copied_keys / elapsed,
        peak_total_bytes=peak_total_bytes,
        peak_extra_storage_ratio=peak_extra_ratio,
        peak_dual_shards=peak_dual_shards,
        shards_released=released,
        checksum_mismatches=checksum_mismatches,
        shard_cutovers=shard_cutovers,
        max_shard_cutover_seconds=max_cutover_seconds,
        time_within_budget=elapsed <= migration_config.time_budget_seconds,
        storage_within_budget=(
            peak_extra_ratio <= migration_config.storage_budget_ratio + 1e-12
        ),
    )
