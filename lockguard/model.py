from __future__ import annotations

from dataclasses import dataclass, field
from enum import Enum
from typing import Any


class DetectionKind(str, Enum):
    NONE = "none"
    CONTENTION = "lock_contention"


class IsolationState(str, Enum):
    HEALTHY = "healthy"
    SUSPECT = "suspect"
    ISOLATED = "isolated"
    RECOVERING = "recovering"


@dataclass(frozen=True, slots=True)
class PathObservation:
    """One externally observed request completion.

    Times are milliseconds on one monotonic simulation/process clock.  Only
    end-to-end timing and path identity are required by the black-box detector.
    Optional fields are useful for real access-log adapters and tests.
    """

    path: str
    arrival_ms: float
    completion_ms: float
    latency_ms: float
    status_code: int = 200
    queue_ms: float | None = None
    handler_ms: float | None = None
    trace_id: str = ""

    @classmethod
    def create(
        cls,
        path: str,
        arrival_ms: float,
        completion_ms: float,
        *,
        status_code: int = 200,
        queue_ms: float | None = None,
        handler_ms: float | None = None,
        trace_id: str = "",
    ) -> "PathObservation":
        latency = max(0.0, completion_ms - arrival_ms)
        if queue_ms is not None and handler_ms is None:
            handler_ms = max(0.0, latency - queue_ms)
        elif handler_ms is not None and queue_ms is None:
            queue_ms = max(0.0, latency - handler_ms)
        return cls(
            path=path,
            arrival_ms=float(arrival_ms),
            completion_ms=float(completion_ms),
            latency_ms=float(latency),
            status_code=status_code,
            queue_ms=None if queue_ms is None else max(0.0, float(queue_ms)),
            handler_ms=None if handler_ms is None else max(0.0, float(handler_ms)),
            trace_id=trace_id,
        )

    def to_dict(self) -> dict[str, Any]:
        return {
            "path": self.path,
            "arrival_ms": self.arrival_ms,
            "completion_ms": self.completion_ms,
            "latency_ms": round(self.latency_ms, 3),
            "status_code": self.status_code,
            "queue_ms": None if self.queue_ms is None else round(self.queue_ms, 3),
            "handler_ms": None if self.handler_ms is None else round(self.handler_ms, 3),
            "trace_id": self.trace_id,
        }


@dataclass(slots=True)
class WindowFeatures:
    path: str
    start_ms: float
    end_ms: float
    sample_count: int
    arrival_rate_per_s: float
    completion_rate_per_s: float
    p50_ms: float
    p95_ms: float
    p99_ms: float
    max_ms: float
    mean_ms: float
    baseline_p99_ms: float
    baseline_p50_ms: float
    spike_count: int
    spike_ratio: float
    extreme_count: int
    extreme_mass_ms: float
    peak_inflight: int
    handler_p99_ms: float = 0.0
    handler_max_ms: float = 0.0
    queue_p99_ms: float = 0.0
    has_timing_breakdown: bool = False
    root_score: float = 0.0
    signals: list[str] = field(default_factory=list)

    def to_dict(self) -> dict[str, Any]:
        return {
            "path": self.path,
            "start_ms": round(self.start_ms, 2),
            "end_ms": round(self.end_ms, 2),
            "sample_count": self.sample_count,
            "arrival_rate_per_s": round(self.arrival_rate_per_s, 3),
            "completion_rate_per_s": round(self.completion_rate_per_s, 3),
            "p50_ms": round(self.p50_ms, 3),
            "p95_ms": round(self.p95_ms, 3),
            "p99_ms": round(self.p99_ms, 3),
            "max_ms": round(self.max_ms, 3),
            "mean_ms": round(self.mean_ms, 3),
            "baseline_p99_ms": round(self.baseline_p99_ms, 3),
            "baseline_p50_ms": round(self.baseline_p50_ms, 3),
            "spike_count": self.spike_count,
            "spike_ratio": round(self.spike_ratio, 4),
            "extreme_count": self.extreme_count,
            "extreme_mass_ms": round(self.extreme_mass_ms, 2),
            "peak_inflight": self.peak_inflight,
            "handler_p99_ms": round(self.handler_p99_ms, 3),
            "handler_max_ms": round(self.handler_max_ms, 3),
            "queue_p99_ms": round(self.queue_p99_ms, 3),
            "has_timing_breakdown": self.has_timing_breakdown,
            "root_score": round(self.root_score, 4),
            "signals": self.signals,
        }


@dataclass(slots=True)
class Detection:
    kind: DetectionKind
    path: str
    lock: str
    detected_at_ms: float
    window_start_ms: float
    window_end_ms: float
    confidence: float
    score: float
    activation_delay_ms: float | None = None
    features: dict[str, Any] = field(default_factory=dict)
    evidence_ticks: int = 1
    reason: str = ""

    def to_dict(self) -> dict[str, Any]:
        return {
            "kind": self.kind.value,
            "path": self.path,
            "lock": self.lock,
            "detected_at_ms": round(self.detected_at_ms, 2),
            "window_start_ms": round(self.window_start_ms, 2),
            "window_end_ms": round(self.window_end_ms, 2),
            "confidence": round(self.confidence, 4),
            "score": round(self.score, 4),
            "activation_delay_ms": None
            if self.activation_delay_ms is None
            else round(self.activation_delay_ms, 2),
            "features": self.features,
            "evidence_ticks": self.evidence_ticks,
            "reason": self.reason,
        }
