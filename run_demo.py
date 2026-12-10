#!/usr/bin/env python3
"""Print one deterministic LockGuard end-to-end demonstration."""

from __future__ import annotations

import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent
if str(ROOT) not in sys.path:
    sys.path.insert(0, str(ROOT))

from lockguard.metrics import percentile
from sim.engine import run_tick_scenario
from sim.evaluate import _healthy_protected_p99, _isolated_delay_max, _single_long_plan
from sim.runner import RunnerOptions


def main() -> int:
    plan = _single_long_plan(1)
    assert plan.fault is not None
    options = RunnerOptions(use_isolated_gate=False, priority_healthy=True)
    protected = run_tick_scenario(plan, options)
    baseline = run_tick_scenario(
        plan, RunnerOptions(enable_isolation=False, use_isolated_gate=False)
    )

    activation = protected.activation_events[0] if protected.activation_events else None
    delay = None if activation is None else activation["activated_at_ms"] - plan.fault.start_ms
    healthy_p99 = _healthy_protected_p99(protected, plan)
    isolated_max = _isolated_delay_max(protected, plan.fault.path)
    baseline_samples = [
        item.latency_ms
        for item in baseline.requests
        if item.path != plan.fault.path
        and plan.fault.start_ms <= item.completion_ms <= plan.fault.start_ms + 2_500.0
    ]
    baseline_p99 = percentile(baseline_samples, 0.99) if baseline_samples else 0.0

    print("LockGuard deterministic demo")
    print(f"  injected long-hold path: {plan.fault.path}")
    print(f"  fault start:             {plan.fault.start_ms:.1f} ms")
    print(f"  detected path:          {protected.detections[0].path if protected.detections else None}")
    print(f"  activation delay:       {delay:.1f} ms (limit 5000 ms)" if delay is not None else "  no detection")
    print(f"  detection score:        {protected.detections[0].score:.3f}" if protected.detections else "")
    print(f"  healthy p99 after iso: {healthy_p99:.1f} ms (limit <120 ms)" if healthy_p99 is not None else "")
    print(f"  isolated delay max:     {isolated_max:.1f} ms (limit 200 ms)")
    print(f"  baseline contention p99:{baseline_p99:.1f} ms without isolation")
    print(f"  requests simulated:     {len(protected.requests)}")
    ok = (
        protected.detections
        and protected.detections[0].path == plan.fault.path
        and delay is not None
        and delay <= 5_000
        and healthy_p99 is not None
        and healthy_p99 < 120
        and isolated_max <= 200
    )
    print("  DEMO GATE:              PASS" if ok else "  DEMO GATE:              FAIL")
    return 0 if ok else 1


if __name__ == "__main__":
    raise SystemExit(main())
