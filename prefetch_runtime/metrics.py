from __future__ import annotations

import resource
from dataclasses import dataclass, field
from typing import Iterable


def percentile(values: Iterable[float], quantile: float) -> float:
    """Nearest-rank percentile; returns 0.0 for an empty sample set."""
    sample = sorted(float(value) for value in values)
    if not sample:
        return 0.0
    if not 0.0 <= quantile <= 1.0:
        raise ValueError("quantile must be in [0, 1]")
    if quantile == 0.0:
        return sample[0]
    if quantile == 1.0:
        return sample[-1]
    rank = max(1, min(len(sample), int(-(-quantile * len(sample)))))
    return sample[rank - 1]


def read_rss_bytes() -> int:
    """Read current resident set size from /proc when available."""
    try:
        with open("/proc/self/status", "r", encoding="ascii") as handle:
            for line in handle:
                if line.startswith("VmRSS:"):
                    return int(line.split()[1]) * 1024
    except (FileNotFoundError, PermissionError, OSError, IndexError, ValueError):
        pass
    # Linux ru_maxrss is KiB; other POSIX platforms may report bytes.
    usage = resource.getrusage(resource.RUSAGE_SELF)
    return int(usage.ru_maxrss) * 1024


@dataclass
class WindowMetric:
    name: str
    started_at_ms: float = 0.0
    completed: int = 0
    duplicate_deliveries: int = 0
    delivery_attempts: int = 0
    delivery_latencies_ms: list[float] = field(default_factory=list)
    upstream_latencies_ms: list[float] = field(default_factory=list)
    unacked_samples: list[tuple[float, int, int]] = field(default_factory=list)
    rss_samples_bytes: list[int] = field(default_factory=list)

    def record_latency(self, latency_ms: float) -> None:
        self.delivery_latencies_ms.append(float(latency_ms))

    def record_upstream(self, latency_ms: float) -> None:
        self.upstream_latencies_ms.append(float(latency_ms))

    def record_unacked(self, now_ms: float, unacked: int, target: int) -> None:
        self.unacked_samples.append((float(now_ms), int(unacked), int(target)))

    def record_rss(self, rss_bytes: int | None = None) -> None:
        self.rss_samples_bytes.append(int(read_rss_bytes() if rss_bytes is None else rss_bytes))

    def summary(self) -> dict[str, float | int | None]:
        total_attempts = self.delivery_attempts or self.completed
        duplicate_rate = (
            self.duplicate_deliveries / total_attempts if total_attempts else 0.0
        )
        unacked = [item[1] for item in self.unacked_samples]
        targets = [item[2] for item in self.unacked_samples]
        high_unacked = [
            item[1] for item in self.unacked_samples
            if item[2] <= max(targets, default=1) * 0.35 + 1
        ]
        return {
            "delivery_attempts": self.delivery_attempts,
            "completed": self.completed,
            "duplicate_deliveries": self.duplicate_deliveries,
            "duplicate_rate": duplicate_rate,
            "delivery_p50_ms": percentile(self.delivery_latencies_ms, 0.50),
            "delivery_p99_ms": percentile(self.delivery_latencies_ms, 0.99),
            "upstream_p99_ms": percentile(self.upstream_latencies_ms, 0.99),
            "unacked_max": max(unacked, default=0),
            "unacked_avg": sum(unacked) / len(unacked) if unacked else 0.0,
            "high_window_unacked_avg": (
                sum(high_unacked) / len(high_unacked) if high_unacked else 0.0
            ),
            "target_min": min(targets, default=0),
            "target_avg": sum(targets) / len(targets) if targets else 0.0,
            "rss_peak_bytes": max(self.rss_samples_bytes, default=read_rss_bytes()),
        }


@dataclass
class MetricsCollector:
    windows: dict[str, WindowMetric] = field(default_factory=dict)

    def window(self, name: str, started_at_ms: float = 0.0) -> WindowMetric:
        if name not in self.windows:
            self.windows[name] = WindowMetric(name=name, started_at_ms=started_at_ms)
        return self.windows[name]

    def report(self) -> dict[str, dict[str, float | int | None]]:
        return {name: window.summary() for name, window in self.windows.items()}
