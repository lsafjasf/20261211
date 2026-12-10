"""Serializable result and reporting models."""

from __future__ import annotations

from dataclasses import asdict, dataclass, field
from typing import Any


@dataclass(frozen=True, slots=True)
class CallResult:
    """Metadata returned for one request bound to exactly one generation."""

    call_id: str
    plugin_id: str
    generation_id: int
    method: str
    value: Any
    queue_wait_ms: float
    execution_ms: float
    total_ms: float

    def as_dict(self) -> dict[str, Any]:
        data = asdict(self)
        data["value"] = self.value
        return data


@dataclass(slots=True)
class ReclamationReport:
    """Bounded cleanup evidence for one retired plugin generation."""

    plugin_id: str
    generation_id: int
    state: str
    shutdown_seconds: float
    active_calls_remaining: int
    open_handles_remaining: int
    background_tasks_remaining: int
    active_callbacks_remaining: int
    live_managed_threads: int
    completed_calls: int
    failed_calls: int
    queue_timeouts: int
    handle_close_errors: list[str] = field(default_factory=list)
    callback_errors: list[str] = field(default_factory=list)
    timed_out: bool = False

    @property
    def residual_zero(self) -> bool:
        return (
            self.active_calls_remaining == 0
            and self.open_handles_remaining == 0
            and self.background_tasks_remaining == 0
            and self.active_callbacks_remaining == 0
            and self.live_managed_threads == 0
            and not self.timed_out
        )

    def as_dict(self) -> dict[str, Any]:
        return asdict(self)


@dataclass(frozen=True, slots=True)
class SwitchReport:
    """Timing and cleanup report for one load/reload/unload operation."""

    plugin_id: str
    old_generation_id: int | None
    new_generation_id: int
    activation_seconds: float
    total_seconds: float
    old_reclamation: ReclamationReport | None

    @property
    def within_switch_slo(self) -> bool:
        return self.total_seconds <= 8.0

    def as_dict(self) -> dict[str, Any]:
        return {
            "plugin_id": self.plugin_id,
            "old_generation_id": self.old_generation_id,
            "new_generation_id": self.new_generation_id,
            "activation_seconds": self.activation_seconds,
            "total_seconds": self.total_seconds,
            "within_switch_slo": self.within_switch_slo,
            "old_reclamation": (
                self.old_reclamation.as_dict() if self.old_reclamation else None
            ),
        }
