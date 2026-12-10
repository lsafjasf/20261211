from __future__ import annotations

from dataclasses import dataclass
from enum import StrEnum
from hashlib import sha256
from math import isfinite
from typing import Any


class LeaseState(StrEnum):
    READY = "ready"
    DISPATCHED = "dispatched"
    MISSED = "missed"


@dataclass(frozen=True, slots=True)
class TaskSpec:
    task_id: str
    window_start: float
    window_end: float
    idempotency_key: str | None = None
    payload: str = ""

    def validate(self) -> None:
        if not self.task_id or not self.task_id.strip():
            raise ValueError("task_id must not be empty")
        if not isfinite(self.window_start) or not isfinite(self.window_end):
            raise ValueError("window bounds must be finite")
        if self.window_end < self.window_start:
            raise ValueError("window_end must be >= window_start")
        if not isinstance(self.payload, str):
            raise TypeError("payload must be a string")
        if self.idempotency_key is not None:
            if not self.idempotency_key or len(self.idempotency_key) > 256:
                raise ValueError("idempotency_key must contain 1..256 characters")

    def resolved_idempotency_key(self) -> str:
        if self.idempotency_key:
            return self.idempotency_key
        material = (
            f"{self.task_id}\0{self.window_start:.6f}\0"
            f"{self.window_end:.6f}\0{self.payload}"
        )
        return sha256(material.encode("utf-8")).hexdigest()


@dataclass(frozen=True, slots=True)
class TaskLease:
    task_id: str
    idempotency_key: str
    window_start: float
    window_end: float
    payload: str
    state: LeaseState
    assigned_cluster: str | None
    lease_seq: int
    submitted_at: float
    dispatched_at: float | None
    missed_at: float | None
    last_error: str | None

    @property
    def lateness_seconds(self) -> float:
        if self.dispatched_at is None:
            return 0.0
        return max(0.0, self.dispatched_at - self.window_start)

    @classmethod
    def from_row(cls, row: Any) -> TaskLease:
        return cls(
            task_id=row["task_id"],
            idempotency_key=row["idempotency_key"],
            window_start=row["window_start"],
            window_end=row["window_end"],
            payload=row["payload"],
            state=LeaseState(row["state"]),
            assigned_cluster=row["assigned_cluster"],
            lease_seq=row["lease_seq"],
            submitted_at=row["submitted_at"],
            dispatched_at=row["dispatched_at"],
            missed_at=row["missed_at"],
            last_error=row["last_error"],
        )


@dataclass(frozen=True, slots=True)
class DispatchOutcome:
    leases: tuple[TaskLease, ...]
    missed: int
    failed: int
    max_lateness_seconds: float


@dataclass(frozen=True, slots=True)
class LedgerStats:
    total: int
    ready: int
    dispatched: int
    missed: int
    duplicate_claims: int
    max_lateness_seconds: float
    missed_rate: float
    clusters: tuple[str, ...]
