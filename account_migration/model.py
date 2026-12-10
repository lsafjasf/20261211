"""Thresholds and the report contract used by the migration gate."""

from __future__ import annotations

from dataclasses import dataclass


@dataclass(frozen=True)
class Limits:
    max_write_failure_rate: float = 0.0001
    max_cross_account_reads: int = 0
    max_duration_seconds: float = 20.0
    max_write_delay_seconds: float = 5.0
    max_extra_storage_ratio: float = 0.25
    max_concurrent_migrations: int = 1


@dataclass(frozen=True)
class MigrationReport:
    """Evidence emitted by one completed account switchover.

    ``account_data_bytes`` is the logical size of the migrated account. The
    destination's reserved capacity is not migration overhead. Transient
    storage includes target copy-on-write pages, retained source WAL and the
    five-second write buffer.
    """

    account_id: str
    completed: bool
    write_attempts: int
    write_failures: int
    cross_account_reads: int
    duration_seconds: float
    max_write_delay_seconds: float
    account_data_bytes: int
    extra_storage_bytes: int
    max_concurrent_migrations: int

    @property
    def write_failure_rate(self) -> float:
        if self.write_attempts == 0:
            return 0.0
        return self.write_failures / self.write_attempts

    @property
    def extra_storage_ratio(self) -> float:
        if self.account_data_bytes <= 0:
            return float("inf")
        return self.extra_storage_bytes / self.account_data_bytes


@dataclass(frozen=True)
class SloCheck:
    name: str
    passed: bool
    detail: str
