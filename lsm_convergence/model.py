"""Domain types and policy constants for local LSM convergence plans."""

from __future__ import annotations

import hashlib
from dataclasses import dataclass, field
from enum import Enum

PLAN_DELAY_SECONDS = 300.0
MEMORY_LIMIT_MIB = 512
ADDITIONAL_CPU_BUDGET_FRACTION = 0.20
DEFAULT_BATCH_SIZE = 128
DEFAULT_PLAN_ID = "benchmark-local-convergence-plan"


class ConflictKind(str, Enum):
    SEQUENCE_INVERSION = "sequence_inversion"
    PAYLOAD_DIVERGENCE = "payload_divergence"
    TOMBSTONE_CONFLICT = "tombstone_conflict"


class ActionType(str, Enum):
    CONVERGE_VALUE = "converge_value"
    CONVERGE_TOMBSTONE = "converge_tombstone"


class PlanStatus(str, Enum):
    DRAFT = "draft"
    READY = "ready"
    APPLIED = "applied"
    FAILED = "failed"


class JobStatus(str, Enum):
    WAITING = "waiting"
    RUNNING = "running"
    COMPLETED = "completed"
    FAILED = "failed"


def value_digest(value: bytes | None) -> str:
    return hashlib.sha256(value or b"").hexdigest()


@dataclass(frozen=True, slots=True)
class CommittedVersion:
    key: str
    sequence: int
    value: bytes | None
    committed_at: float
    commit_id: str

    @property
    def digest(self) -> str:
        return value_digest(self.value)

    @property
    def is_tombstone(self) -> bool:
        return self.value is None

    def matches(self, other: "CommittedVersion | Record") -> bool:
        return (
            self.key == other.key
            and self.sequence == other.sequence
            and self.value == getattr(other, "value", None)
            and self.digest == getattr(other, "digest", self.digest)
        )


@dataclass(slots=True)
class Record:
    key: str
    sequence: int
    value: bytes | None
    layer: int
    segment: str
    committed_at: float
    record_id: str
    retired: bool = False

    @property
    def digest(self) -> str:
        return value_digest(self.value)

    @property
    def is_tombstone(self) -> bool:
        return self.value is None


@dataclass(frozen=True, slots=True)
class ConflictEvidence:
    key: str
    kind: ConflictKind
    expected_sequence: int
    expected_digest: str
    candidate_ids: tuple[str, ...]
    reason: str


@dataclass(frozen=True, slots=True)
class ConvergenceAction:
    key: str
    kind: ConflictKind
    action_type: ActionType
    target: CommittedVersion
    superseded_record_ids: tuple[str, ...]
    convergence_layer: int = 0


@dataclass(slots=True)
class ConvergencePlan:
    plan_id: str
    created_at: float
    delay_seconds: float
    actions: list[ConvergenceAction] = field(default_factory=list)
    status: PlanStatus = PlanStatus.READY

    @property
    def action_count(self) -> int:
        return len(self.actions)

    @property
    def is_empty(self) -> bool:
        return not self.actions

    def keys(self) -> list[str]:
        return [action.key for action in self.actions]

    def is_eligible(self, now: float) -> bool:
        return now >= self.created_at + self.delay_seconds


@dataclass(frozen=True, slots=True)
class LookupResult:
    key: str
    found: bool
    value: bytes | None
    sequence: int | None
    conflict: bool
    plan_id: str | None = None
    conflict_kind: str | None = None
