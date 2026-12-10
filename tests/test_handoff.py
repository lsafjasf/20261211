from __future__ import annotations

import sys
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "src"))

from queue_handoff import (  # noqa: E402
    FencedError,
    HandoffCoordinator,
    IdempotencyLedger,
    SimulationConfig,
    ShardState,
    all_gates_passed,
    capacity_requirement,
    evaluate_report,
    plan_batches,
    run_backlog_migration,
)


class CapacityPlannerTests(unittest.TestCase):
    def test_million_backlog_rate_budget(self) -> None:
        required_rate = 1_000_000 / 720
        self.assertAlmostEqual(required_rate, 1388.8888889, places=4)
        self.assertLessEqual(required_rate, 0.70 * 2000)

    def test_default_capacity_has_margin_for_hard_switch(self) -> None:
        planned = capacity_requirement(
            shard_count=16,
            migration_ratio=0.70,
            max_switch_seconds=1.05,
            processing_tail_seconds=1.5,
        )
        conservative = capacity_requirement(
            shard_count=16,
            migration_ratio=0.70,
            max_switch_seconds=30.0,
            processing_tail_seconds=2.0,
        )
        self.assertLess(planned.required_baseline_rate, 2000)
        self.assertLess(conservative.required_baseline_rate, 2400)

    def test_batch_plan_covers_all_shards(self) -> None:
        batches = plan_batches(16, 2)
        self.assertEqual(len(batches), 8)
        self.assertEqual([shard for batch in batches for shard in batch], list(range(16)))


class ManifestHandoffTests(unittest.TestCase):
    def test_active_unacked_leases_move_with_ownership(self) -> None:
        old_state = ShardState("queue", 0, 0, 5, epoch=1)
        new_state = ShardState("queue", 0, 0, 5, epoch=0)
        coordinator = HandoffCoordinator()

        leases = [
            old_state.issue_lease(now_tick=10, ttl_ticks=100, consumer_id=f"c{i}")
            for i in range(4)
        ]
        self.assertIsNotNone(leases[0])
        assert leases[0] is not None

        old_state.seal()
        manifest, migrated = coordinator.transfer_one(old_state, new_state, now_tick=20)

        self.assertEqual(migrated, 4)
        self.assertTrue(ShardState.verify_manifest(manifest))
        self.assertEqual(new_state.epoch, 2)
        self.assertTrue(old_state.fenced)
        self.assertEqual(set(new_state.leases), {0, 1, 2, 3})
        for lease in leases:
            assert lease is not None
            self.assertEqual(new_state.leases[lease.seq].token, lease.token)
            self.assertTrue(new_state.leases[lease.seq].migrated)

        with self.assertRaises(FencedError):
            old_state.acknowledge(1, leases[1].token, old_state.epoch)

        late_ack = coordinator.forward_late_ack(
            old_state, new_state, seq=1, token=leases[1].token
        )
        self.assertEqual(late_ack.status, "ACKED")
        self.assertNotIn(1, new_state.leases)
        self.assertIn(1, new_state.ack_gaps)

        ordered_ack = new_state.acknowledge(0, leases[0].token, new_state.epoch)
        self.assertEqual(ordered_ack.status, "ACKED")
        self.assertEqual(new_state.ack_cursor, 1)
        self.assertNotIn(1, new_state.ack_gaps)

        duplicate = new_state.acknowledge(0, leases[0].token, new_state.epoch)
        self.assertEqual(duplicate.status, "DUPLICATE")

        next_lease = new_state.issue_lease(
            now_tick=30, ttl_ticks=100, consumer_id="c-new"
        )
        self.assertIsNotNone(next_lease)
        self.assertEqual(next_lease.seq, 4)

    def test_stale_token_cannot_ack_new_attempt(self) -> None:
        state = ShardState("queue", 0, 0, 1, epoch=1)
        first = state.issue_lease(0, 10, "consumer")
        assert first is not None
        state.expire_due_leases(10)
        second = state.issue_lease(11, 10, "consumer")
        assert second is not None

        with self.assertRaises(Exception):
            state.acknowledge(0, first.token, state.epoch)
        result = state.acknowledge(0, second.token, state.epoch)
        self.assertEqual(result.status, "ACKED")


class IdempotencyTests(unittest.TestCase):
    def test_repeated_delivery_has_one_side_effect(self) -> None:
        ledger = IdempotencyLedger()
        first = ledger.process("0:7")
        second = ledger.process("0:7")

        self.assertTrue(first.first_processing)
        self.assertFalse(second.first_processing)
        self.assertEqual(ledger.side_effects, 1)
        self.assertEqual(ledger.duplicate_process_calls, 1)

    def test_producer_key_is_idempotent_before_cutover(self) -> None:
        state = ShardState("queue", 0, 0, 0, epoch=1)
        first = state.append(producer_key="producer-1")
        second = state.append(producer_key="producer-1")
        third = state.append(producer_key="producer-2")

        self.assertEqual(first.seq, 0)
        self.assertFalse(first.duplicate)
        self.assertEqual(second.seq, 0)
        self.assertTrue(second.duplicate)
        self.assertEqual(third.seq, 1)

        state.seal()
        with self.assertRaises(FencedError):
            state.append(producer_key="producer-3")


class SimulationTests(unittest.TestCase):
    def test_small_migration_preserves_all_records(self) -> None:
        config = SimulationConfig(
            total_records=1000,
            shard_count=4,
            batch_size=2,
            baseline_rate_per_second=800,
            service_delay_seconds=0.2,
            seal_to_activate_seconds=0.3,
            route_convergence_seconds=0.1,
            first_batch_at_seconds=0.1,
            batch_interval_seconds=0.2,
        )
        report = run_backlog_migration(config)
        self.assertEqual(report.side_effects, 1000)
        self.assertEqual(report.lost_records, 0)
        self.assertEqual(report.duplicate_process_calls, 0)
        self.assertLessEqual(report.max_switch_window_seconds, 30)
        self.assertEqual(len(report.batches), 2)

    def test_full_million_scenario_passes_all_gates(self) -> None:
        report = run_backlog_migration()
        gates = evaluate_report(report)
        failed = [name for name, passed in gates.items() if not passed]
        self.assertEqual(failed, [], msg=f"failed gates: {failed}")
        self.assertTrue(all_gates_passed(gates))
        self.assertGreater(report.leases_migrated, 0)
        self.assertLessEqual(report.drain_time_seconds, 720)
        self.assertLessEqual(report.max_switch_window_seconds, 30)


if __name__ == "__main__":
    unittest.main(verbosity=2)
