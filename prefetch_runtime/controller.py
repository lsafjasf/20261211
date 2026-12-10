from __future__ import annotations

from dataclasses import dataclass, replace
from enum import Enum


class LatencyMode(str, Enum):
    NORMAL = "normal"
    HIGH = "high"


@dataclass(frozen=True)
class BudgetConfig:
    base_budget: int = 1024
    min_budget: int = 96
    latency_low_ms: float = 25.0
    latency_high_ms: float = 75.0
    high_reduction_ratio: float = 0.70
    ewma_alpha: float = 0.35
    enter_samples: int = 2
    exit_samples: int = 3
    metadata_bytes_per_message: int = 256
    memory_budget_bytes: int = 320 * 1024 * 1024

    def __post_init__(self) -> None:
        if self.base_budget < 1:
            raise ValueError("base_budget must be positive")
        if not 0 < self.min_budget <= self.base_budget:
            raise ValueError("min_budget must be within (0, base_budget]")
        if self.latency_low_ms <= 0 or self.latency_high_ms <= self.latency_low_ms:
            raise ValueError("latency thresholds must be ordered and positive")
        if not 0 <= self.high_reduction_ratio <= 0.95:
            raise ValueError("high_reduction_ratio must be in [0, 0.95]")
        if not 0 < self.ewma_alpha <= 1:
            raise ValueError("ewma_alpha must be in (0, 1]")


@dataclass(frozen=True)
class BudgetDecision:
    target_budget: int
    latency_ewma_ms: float
    ratio: float
    mode: LatencyMode
    high_latency: bool
    memory_limited: bool


class PrefetchBudgetController:
    """Map upstream latency to a bounded number of unacknowledged messages."""

    def __init__(self, config: BudgetConfig | None = None) -> None:
        self.config = config or BudgetConfig()
        self.latency_ewma_ms: float | None = None
        self.mode = LatencyMode.NORMAL
        self._high_streak = 0
        self._normal_streak = 0
        self.decision_count = 0

    def reset(self) -> None:
        self.latency_ewma_ms = None
        self.mode = LatencyMode.NORMAL
        self._high_streak = 0
        self._normal_streak = 0
        self.decision_count = 0

    def latency_ratio(self, latency_ms: float) -> float:
        cfg = self.config
        floor_ratio = 1.0 - cfg.high_reduction_ratio
        if latency_ms <= cfg.latency_low_ms:
            return 1.0
        if latency_ms >= cfg.latency_high_ms:
            return floor_ratio
        span = cfg.latency_high_ms - cfg.latency_low_ms
        progress = (latency_ms - cfg.latency_low_ms) / span
        return 1.0 - cfg.high_reduction_ratio * progress

    def update(self, upstream_latency_ms: float,
               average_message_bytes: int = 1024) -> BudgetDecision:
        if upstream_latency_ms < 0 or not isinstance(upstream_latency_ms, (int, float)):
            raise ValueError("upstream_latency_ms must be non-negative")
        if average_message_bytes < 0:
            raise ValueError("average_message_bytes must be non-negative")

        cfg = self.config
        if self.latency_ewma_ms is None:
            self.latency_ewma_ms = float(upstream_latency_ms)
        else:
            alpha = cfg.ewma_alpha
            self.latency_ewma_ms = (
                alpha * float(upstream_latency_ms)
                + (1.0 - alpha) * self.latency_ewma_ms
            )

        ewma = self.latency_ewma_ms
        if self.mode == LatencyMode.NORMAL:
            if ewma >= cfg.latency_high_ms:
                self._high_streak += 1
            else:
                self._high_streak = 0
            if self._high_streak >= cfg.enter_samples:
                self.mode = LatencyMode.HIGH
                self._normal_streak = 0
        else:
            if ewma <= cfg.latency_low_ms:
                self._normal_streak += 1
            else:
                self._normal_streak = 0
            if self._normal_streak >= cfg.exit_samples:
                self.mode = LatencyMode.NORMAL
                self._high_streak = 0

        latency_target = max(
            cfg.min_budget,
            int(round(cfg.base_budget * self.latency_ratio(ewma))),
        )
        bytes_per_slot = max(
            cfg.metadata_bytes_per_message,
            average_message_bytes + cfg.metadata_bytes_per_message,
        )
        memory_budget = max(
            cfg.min_budget,
            cfg.memory_budget_bytes // bytes_per_slot,
        )
        memory_limited = latency_target > memory_budget
        target = max(cfg.min_budget, min(latency_target, memory_budget, cfg.base_budget))

        self.decision_count += 1
        return BudgetDecision(
            target_budget=target,
            latency_ewma_ms=ewma,
            ratio=target / cfg.base_budget,
            mode=self.mode,
            high_latency=self.mode == LatencyMode.HIGH,
            memory_limited=memory_limited,
        )

    def credits(self, unacked_count: int, decision: BudgetDecision) -> int:
        if unacked_count < 0:
            raise ValueError("unacked_count must be non-negative")
        return max(0, decision.target_budget - unacked_count)
