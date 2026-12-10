import unittest
from dataclasses import replace

from lsm_convergence import (
    BackgroundConvergenceScheduler,
    CommitLog,
    ConflictDetector,
    ConflictKind,
    ConvergencePlan,
    ConvergenceWorker,
    LocalConvergenceEngine,
    MemoryBudgetExceeded,
    Record,
    ResourcePolicy,
    ScenarioConfig,
    PlanVerifier,
    LSMTree,
    build_scenario,
)


class CommitLogTests(unittest.TestCase):
    def test_latest_version_wins_and_rejects_regression(self) -> None:
        log = CommitLog()
        first = log.commit("k", 1, b"old", 1.0, "c1")
        second = log.commit("k", 2, b"new", 2.0, "c2")
        self.assertIs(log.latest("k"), second)
        self.assertEqual(len(log), 1)
        with self.assertRaises(ValueError):
            log.commit("k", 1, b"regressed", 3.0, "c3")
        self.assertEqual(first.value, b"old")


class DetectorTests(unittest.TestCase):
    def test_normal_multi_layer_chain_is_healthy(self) -> None:
        log = CommitLog()
        log.commit("healthy-chain", 2, b"latest-value", 2.0, "commit")
        tree = LSMTree.default_tree()
        old = Record("healthy-chain", 1, b"old-value", 2, "l1", 1.0, "old-id")
        new = Record("healthy-chain", 2, b"latest-value", 0, "memtable-0", 2.0, "new-id")
        tree.layers[2].tables[0].records.append(old)
        tree.layers[0].tables[0].records.append(new)
        for layer in tree.layers:
            for table in layer.tables:
                table.finalize()

        detector = ConflictDetector(log)
        self.assertIsNone(detector.detect("healthy-chain", tree.candidates("healthy-chain")))

    def test_all_three_injected_conflict_kinds_are_classified(self) -> None:
        scenario = build_scenario(ScenarioConfig(total_keys=40, conflicts_per_kind=2, value_size=16))
        engine = LocalConvergenceEngine(scenario.tree, scenario.commit_log)
        plan = engine.generate_plan()
        kinds = {action.key: action.kind for action in plan.actions}
        self.assertEqual(plan.action_count, 6)
        self.assertEqual(set(kinds.values()), set(ConflictKind))
        for key, expected_kind in scenario.conflict_kinds.items():
            self.assertEqual(kinds[key], expected_kind)


class PlanVerificationTests(unittest.TestCase):
    def test_full_plan_matches_exact_conflict_key_set(self) -> None:
        scenario = build_scenario(ScenarioConfig(total_keys=48, conflicts_per_kind=4, value_size=24))
        engine = LocalConvergenceEngine(scenario.tree, scenario.commit_log)
        plan = engine.generate_plan()
        verification = engine.verify_plan(plan, scenario.conflict_keys)
        self.assertTrue(verification.passed)
        self.assertEqual(verification.consistency_rate, 1.0)
        self.assertEqual(verification.consistent_count, 12)

        verifier = PlanVerifier(scenario.commit_log)
        last_key = scenario.conflict_keys[-1]
        with_extra = verifier.verify(plan, scenario.conflict_keys[:-1])
        self.assertFalse(with_extra.passed)
        self.assertEqual(with_extra.missing_keys, [])
        self.assertEqual(with_extra.extra_keys, [last_key])

        with_missing = verifier.verify(plan, [*scenario.conflict_keys, "missing-key"])
        self.assertFalse(with_missing.passed)
        self.assertEqual(with_missing.missing_keys, ["missing-key"])
        self.assertEqual(with_missing.extra_keys, [])

    def test_healthy_key_set_produces_empty_plan(self) -> None:
        scenario = build_scenario(ScenarioConfig(total_keys=32, conflicts_per_kind=2, value_size=16))
        planner = LocalConvergenceEngine(scenario.tree, scenario.commit_log).planner
        plan = planner.build_plan(keys=scenario.healthy_keys)
        self.assertTrue(plan.is_empty)

    def test_verifier_rejects_tampered_action_target(self) -> None:
        scenario = build_scenario(ScenarioConfig(total_keys=48, conflicts_per_kind=4, value_size=24))
        engine = LocalConvergenceEngine(scenario.tree, scenario.commit_log)
        plan = engine.generate_plan()
        action = next(item for item in plan.actions if item.target.value is not None)
        tampered_target = replace(action.target, value=b"tampered-latest-value")
        tampered_plan = ConvergencePlan(
            plan_id=plan.plan_id,
            created_at=plan.created_at,
            delay_seconds=plan.delay_seconds,
            actions=[replace(action, target=tampered_target)],
        )
        verification = PlanVerifier(scenario.commit_log).verify(tampered_plan, [action.key])
        self.assertFalse(verification.passed)
        self.assertEqual(verification.consistent_count, 0)
        self.assertEqual(len(verification.mismatches), 1)


class LookupAndWorkerTests(unittest.TestCase):
    def test_conflict_lookup_returns_committed_latest_and_worker_converges(self) -> None:
        scenario = build_scenario(ScenarioConfig(total_keys=48, conflicts_per_kind=4, value_size=32))
        engine = LocalConvergenceEngine(scenario.tree, scenario.commit_log)
        plan = engine.generate_plan()

        conflict_key = scenario.conflict_keys[0]
        result = engine.lookup(conflict_key)
        expected = scenario.commit_log.latest(conflict_key)
        self.assertTrue(result.conflict)
        self.assertEqual(result.value, expected.value)
        self.assertEqual(result.sequence, expected.sequence)
        self.assertEqual(engine.metrics.plans_generated, 1)

        healthy_key = scenario.healthy_keys[0]
        healthy_result = engine.lookup(healthy_key)
        healthy_expected = scenario.commit_log.latest(healthy_key)
        self.assertFalse(healthy_result.conflict)
        self.assertEqual(healthy_result.value, healthy_expected.value)

        worker = ConvergenceWorker(scenario.tree, ResourcePolicy(batch_size=3))
        worker_result = worker.run(plan)
        self.assertEqual(worker_result.status, "completed")
        self.assertEqual(worker_result.actions_total, 12)
        self.assertEqual(worker_result.actions_applied, 12)
        self.assertEqual(worker_result.batches, 4)
        self.assertEqual(worker_result.actions_failed, 0)

        for key in scenario.conflict_keys:
            record = scenario.tree.candidates(key)[0]
            committed = scenario.commit_log.latest(key)
            self.assertEqual(record.value, committed.value)
            self.assertEqual(record.sequence, committed.sequence)


class SchedulerAndBudgetTests(unittest.TestCase):
    def test_three_hundred_second_delay_and_memory_guard(self) -> None:
        policy = ResourcePolicy()
        self.assertEqual(policy.delay_seconds, 300.0)
        self.assertEqual(policy.memory_limit_mib, 512)
        self.assertEqual(policy.additional_cpu_budget_fraction, 0.20)
        with self.assertRaises(MemoryBudgetExceeded):
            policy.check_memory(rss_mib=513.0)

        worker = ConvergenceWorker(LSMTree.default_tree(), policy)
        plan = ConvergencePlan("scheduled", created_at=1_000.0, delay_seconds=300.0)
        scheduler = BackgroundConvergenceScheduler(worker, clock=lambda: 9_999.0)
        job = scheduler.schedule(plan)
        self.assertIsNone(scheduler.run_due(job, now=1_299.0))
        self.assertEqual(job.status, "waiting")
        result = scheduler.run_due(job, now=1_300.0)
        self.assertIsNotNone(result)
        self.assertEqual(result.status, "completed")


if __name__ == "__main__":
    unittest.main()
