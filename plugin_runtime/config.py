"""Runtime configuration with the SLO budgets used by the acceptance harness."""

from __future__ import annotations

from dataclasses import dataclass


@dataclass(frozen=True, slots=True)
class RuntimeConfig:
    """Budgets and concurrency limits for one :class:`PluginManager`.

    The defaults encode the task's external SLOs.  Tests and benchmarks may
    lower internal drain budgets to keep runs fast while the validation script
    checks the production-shaped 500 ms queue and 8 s switch limits.
    """

    queue_timeout_seconds: float = 0.5
    call_timeout_seconds: float = 5.0
    call_workers: int = 4
    queue_capacity: int = 256
    drain_timeout_seconds: float = 5.0
    callback_join_timeout_seconds: float = 1.0
    worker_join_timeout_seconds: float = 1.0
    switch_timeout_seconds: float = 8.0
    memory_regression_mb: int = 64

    def __post_init__(self) -> None:
        positive = (
            "queue_timeout_seconds",
            "call_timeout_seconds",
            "drain_timeout_seconds",
            "callback_join_timeout_seconds",
            "worker_join_timeout_seconds",
            "switch_timeout_seconds",
        )
        for name in positive:
            value = getattr(self, name)
            if value <= 0:
                raise ValueError(f"{name} must be positive, got {value}")
        if self.call_workers <= 0:
            raise ValueError("call_workers must be positive")
        if self.queue_capacity <= 0:
            raise ValueError("queue_capacity must be positive")
        if self.memory_regression_mb < 0:
            raise ValueError("memory_regression_mb must be non-negative")
