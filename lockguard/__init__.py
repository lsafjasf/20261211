"""Black-box lock-contention localization and per-path isolation.

The package deliberately depends only on the Python standard library.  The
detector consumes externally observable request timing samples; the simulator
in :mod:`sim` provides a deterministic FIFO lock workload for campaign checks.
"""

from .model import (
    Detection,
    DetectionKind,
    IsolationState,
    PathObservation,
    WindowFeatures,
)
from .detector import ContentionDetector, DetectorConfig
from .isolation import IsolationController, IsolationConfig, PacedAdmission
from .guard import LockGuard, LockGuardConfig
from .metrics import percentile, summarize_latencies

__all__ = [
    "LockGuard",
    "LockGuardConfig",
    "ContentionDetector",
    "DetectorConfig",
    "Detection",
    "DetectionKind",
    "IsolationController",
    "IsolationConfig",
    "IsolationState",
    "PathObservation",
    "PacedAdmission",
    "WindowFeatures",
    "percentile",
    "summarize_latencies",
]
