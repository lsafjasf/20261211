"""Read-heavy online dual-write migration for file metadata catalogs."""

from .coordinator import CutoverBlocked, MigrationCoordinator, VerificationResult
from .dualwrite import DualWriter, RoutingConfig, measure_write_cost
from .gate import evaluate_gate
from .model import ChangeEvent, FileMetadata
from .paths import InvalidPath, canonicalize, split_path, validate_projection
from .store import CatalogStore

__all__ = [
    "CatalogStore",
    "ChangeEvent",
    "CutoverBlocked",
    "DualWriter",
    "FileMetadata",
    "InvalidPath",
    "MigrationCoordinator",
    "RoutingConfig",
    "VerificationResult",
    "canonicalize",
    "evaluate_gate",
    "measure_write_cost",
    "split_path",
    "validate_projection",
]
