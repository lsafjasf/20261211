"""Resource probes and SLO budget guards."""

from __future__ import annotations

import resource
from dataclasses import dataclass
from pathlib import Path

from .model import ADDITIONAL_CPU_BUDGET_FRACTION, DEFAULT_BATCH_SIZE, MEMORY_LIMIT_MIB, PLAN_DELAY_SECONDS


class MemoryBudgetExceeded(RuntimeError):
    pass


def current_rss_mib() -> float:
    try:
        for line in Path("/proc/self/status").read_text(encoding="utf-8").splitlines():
            if line.startswith("VmRSS:"):
                return int(line.split()[1]) / 1024.0
    except OSError:
        pass
    return resource.getrusage(resource.RUSAGE_SELF).ru_maxrss / 1024.0


def peak_rss_mib() -> float:
    return resource.getrusage(resource.RUSAGE_SELF).ru_maxrss / 1024.0


@dataclass(frozen=True, slots=True)
class ResourcePolicy:
    memory_limit_mib: int = MEMORY_LIMIT_MIB
    additional_cpu_budget_fraction: float = ADDITIONAL_CPU_BUDGET_FRACTION
    delay_seconds: float = PLAN_DELAY_SECONDS
    batch_size: int = DEFAULT_BATCH_SIZE

    def check_memory(self, rss_mib: float | None = None) -> float:
        measured = current_rss_mib() if rss_mib is None else rss_mib
        if measured > self.memory_limit_mib:
            raise MemoryBudgetExceeded(
                f"RSS {measured:.1f} MiB exceeds {self.memory_limit_mib} MiB"
            )
        return measured

    def validate(self) -> None:
        if self.memory_limit_mib <= 0:
            raise ValueError("memory limit must be positive")
        if not 0.0 <= self.additional_cpu_budget_fraction <= 1.0:
            raise ValueError("CPU budget fraction must be in [0, 1]")
        if self.delay_seconds < 0:
            raise ValueError("delay must be non-negative")
        if self.batch_size <= 0:
            raise ValueError("batch size must be positive")
