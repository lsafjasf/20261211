"""Per-namespace zero-downtime migration for distributed lock backends."""

from .audit import AuditReport, SafetyAuditor
from .backend import InMemoryLockBackend, LockBackend, StoredLease
from .clock import Clock, FakeClock, SystemClock
from .coordinator import MigrationCoordinator, MigrationResult
from .errors import (
    BackendDecommissioned,
    BackendFrozen,
    CutoverTimeout,
    DistlockError,
    IllegalPhaseTransition,
    LockContended,
    LockTimeout,
)
from .lease import Lease
from .manager import DistributedLockManager
from .metrics import Histogram, Metrics
from .phases import NamespacePhase, PhaseRecord, PhaseStore

__all__ = [
    "AuditReport",
    "BackendDecommissioned",
    "BackendFrozen",
    "Clock",
    "CutoverTimeout",
    "DistlockError",
    "DistributedLockManager",
    "FakeClock",
    "Histogram",
    "IllegalPhaseTransition",
    "InMemoryLockBackend",
    "Lease",
    "LockBackend",
    "LockContended",
    "LockTimeout",
    "Metrics",
    "MigrationCoordinator",
    "MigrationResult",
    "NamespacePhase",
    "PhaseRecord",
    "PhaseStore",
    "SafetyAuditor",
    "StoredLease",
    "SystemClock",
]
