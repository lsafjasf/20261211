#!/usr/bin/env python3
"""Deterministic end-to-end demo for delayed local convergence."""

from __future__ import annotations

import sys

from lsm_convergence import (
    BackgroundConvergenceScheduler,
    ConvergenceWorker,
    LocalConvergenceEngine,
    ResourcePolicy,
    ScenarioConfig,
    build_scenario,
    current_rss_mib,
)


def main() -> int:
    scenario = build_scenario(
        ScenarioConfig(total_keys=96, conflicts_per_kind=6, value_size=48, seed=20261211)
    )
    policy = ResourcePolicy(batch_size=16)
    engine = LocalConvergenceEngine(scenario.tree, scenario.commit_log)

    start_time = 1_800_000_000.0
    plan = engine.generate_plan(now=start_time)
    verification = engine.verify_plan(plan, scenario.conflict_keys)
    print(f"scenario: keys={len(scenario.healthy_keys) + len(scenario.conflict_keys)}")
    print(
        f"conflicts: {len(scenario.conflict_keys)}; plan actions={plan.action_count}; "
        f"consistency={verification.consistency_rate:.0%}"
    )

    for key in scenario.conflict_keys[:3]:
        result = engine.lookup(key)
        committed = scenario.commit_log.latest(key)
        print(
            f"lookup {key}: kind={result.conflict_kind} returned_latest="
            f"{result.value == committed.value}"
        )

    worker = ConvergenceWorker(scenario.tree, policy)
    scheduler = BackgroundConvergenceScheduler(worker)
    job = scheduler.schedule(plan)
    early = scheduler.run_due(job, now=start_time + policy.delay_seconds - 1)
    print(
        f"delay gate: delay={policy.delay_seconds:.0f}s; at 299s run={early}; "
        f"job_status={job.status}"
    )

    result = scheduler.run_due(
        job,
        now=start_time + policy.delay_seconds,
        bytes_written_estimate=plan.action_count * (48 + 272),
    )
    assert result is not None and result.status == "completed"
    print(
        f"background worker: applied={result.actions_applied}/{result.actions_total}; "
        f"batches={result.batches}; failures={result.actions_failed}; "
        f"cpu={result.cpu_seconds:.6f}s"
    )

    failures = 0
    for key in scenario.conflict_keys:
        record = scenario.tree.candidates(key)[0]
        committed = scenario.commit_log.latest(key)
        if record.value != committed.value or record.sequence != committed.sequence:
            failures += 1
    for key in scenario.healthy_keys:
        record = scenario.tree.candidates(key)[0]
        committed = scenario.commit_log.latest(key)
        if record.value != committed.value or record.sequence != committed.sequence:
            failures += 1

    print(f"post-convergence verification failures={failures}; RSS={current_rss_mib():.1f} MiB")
    if not verification.passed or failures != 0 or result.actions_failed != 0:
        print("DEMO FAIL")
        return 1
    print("DEMO PASS")
    return 0


if __name__ == "__main__":
    sys.exit(main())
