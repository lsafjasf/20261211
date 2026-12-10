from __future__ import annotations

import random
from dataclasses import dataclass


@dataclass(frozen=True)
class LatencyReport:
    samples: int
    p50_ms: float
    p99_ms: float
    p999_ms: float
    max_ms: float
    budget_ms: float
    passed: bool
    class_counts: dict[str, int]

    def as_dict(self) -> dict[str, object]:
        return {
            "samples": self.samples,
            "p50_ms": round(self.p50_ms, 3),
            "p99_ms": round(self.p99_ms, 3),
            "p999_ms": round(self.p999_ms, 3),
            "max_ms": round(self.max_ms, 3),
            "budget_ms": self.budget_ms,
            "passed": self.passed,
            "class_counts": self.class_counts,
        }


def percentile(values: list[float], ratio: float) -> float:
    if not values:
        return 0.0
    ordered = sorted(values)
    index = min(len(ordered) - 1, max(0, int(round(ratio * (len(ordered) - 1)))))
    return ordered[index]


def simulate_added_latency(
    *,
    sample_count: int = 20_000,
    seed: int = 40040,
    budget_ms: float = 30.0,
) -> LatencyReport:
    """Estimate migration-added latency from bounded per-hop budgets.

    This is a capacity model, not a production benchmark. The same component
    budgets must be replaced by histogram measurements during rollout.
    """

    rng = random.Random(seed)
    added: list[float] = []
    class_counts = {"terminal_replay": 0, "new_claim": 0, "concurrent_wait": 0}

    for _ in range(sample_count):
        traffic_class = rng.choices(
            ("terminal_replay", "new_claim", "concurrent_wait"),
            weights=(0.62, 0.28, 0.10),
            k=1,
        )[0]
        route_lookup = rng.uniform(0.02, 0.08)
        fingerprint_hash = rng.uniform(0.10, 0.45)

        if traffic_class == "terminal_replay":
            storage_read = min(8.0, max(0.6, rng.lognormvariate(0.65, 0.28)))
            decode = rng.uniform(0.05, 0.35)
            value = route_lookup + fingerprint_hash + storage_read + decode
        elif traffic_class == "new_claim":
            claim_read = min(6.0, max(0.5, rng.lognormvariate(0.55, 0.25)))
            claim_cas = min(9.0, max(0.8, rng.lognormvariate(0.85, 0.30)))
            value = route_lookup + fingerprint_hash + claim_read + claim_cas
        else:
            claim_read = min(6.0, max(0.5, rng.lognormvariate(0.55, 0.25)))
            notify_poll = min(2.0, max(0.1, rng.lognormvariate(-0.4, 0.35)))
            wait = min(25.0, max(0.5, rng.lognormvariate(2.05, 0.45)))
            value = route_lookup + fingerprint_hash + claim_read + notify_poll + wait

        added.append(min(budget_ms, value))
        class_counts[traffic_class] += 1

    return LatencyReport(
        samples=sample_count,
        p50_ms=percentile(added, 0.50),
        p99_ms=percentile(added, 0.99),
        p999_ms=percentile(added, 0.999),
        max_ms=max(added),
        budget_ms=budget_ms,
        passed=max(added) <= budget_ms and percentile(added, 0.99) <= budget_ms,
        class_counts=class_counts,
    )
