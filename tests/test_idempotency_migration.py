from __future__ import annotations

import unittest

from idempotency_migration.correctness import run_correctness_scenarios
from idempotency_migration.cutover import simulate_global_cutover
from idempotency_migration.effects import IdempotentEffectLog
from idempotency_migration.latency import simulate_added_latency
from idempotency_migration.migration import (
    MigrationConfig,
    simulate_shard_wave,
)
from idempotency_migration.model import (
    IdempotentRequest,
    RecordState,
    ResponseSnapshot,
)
from idempotency_migration.protocol import (
    IdempotencyService,
    VirtualClock,
    WorkerCrash,
)
from idempotency_migration.store import ClusterStore


def request(index: int = 1, body: bytes = b'{"x":1}') -> IdempotentRequest:
    return IdempotentRequest(
        tenant_id="tenant",
        scope="payment",
        method="post",
        path=f"/orders/{index}/",
        body=body,
        idempotency_key=f"key-{index}",
        query={"b": "2", "a": "1"},
    )


class FingerprintTests(unittest.TestCase):
    def test_same_canonical_request_has_same_fingerprint(self) -> None:
        first = request(1)
        second = IdempotentRequest(
            tenant_id="tenant",
            scope="payment",
            method="POST",
            path="/orders/1",
            body=b'{"x":1}',
            idempotency_key="key-1",
            query={"a": "1", "b": "2"},
        )
        self.assertEqual(first.fingerprint(), second.fingerprint())
        self.assertEqual(first.effect_token(), second.effect_token())

    def test_different_request_material_changes_fingerprint(self) -> None:
        base = request(1)
        changed_body = request(1, b'{"x":2}')
        changed_key = IdempotentRequest(
            tenant_id="tenant", scope="payment", method="POST",
            path="/orders/1", body=b'{"x":1}', idempotency_key="other",
        )
        self.assertNotEqual(base.fingerprint(), changed_body.fingerprint())
        self.assertNotEqual(base.fingerprint(), changed_key.fingerprint())


class StoreCasTests(unittest.TestCase):
    def test_create_and_version_cas(self) -> None:
        store = ClusterStore("test")
        req = request()
        service = IdempotencyService(store, IdempotentEffectLog(), VirtualClock())
        claim = service.claim_request(req, "owner")
        self.assertEqual(len(store), 1)
        duplicate_create = claim.record
        self.assertFalse(store.compare_and_swap(0, duplicate_create))
        completed = claim.record.with_version(state=RecordState.SUCCEEDED)
        self.assertTrue(store.compare_and_swap(claim.record.version, completed))
        stale_update = claim.record.with_version(state=RecordState.REJECTED)
        self.assertFalse(store.compare_and_swap(claim.record.version, stale_update))


class ProtocolCorrectnessTests(unittest.TestCase):
    def test_success_replay_does_not_call_operation_again(self) -> None:
        effects = IdempotentEffectLog()
        store = ClusterStore("test")
        clock = VirtualClock()
        service = IdempotencyService(store, effects, clock)
        calls = 0

        def operation() -> bytes:
            nonlocal calls
            calls += 1
            return b"ok"

        first = service.handle(request(), operation, "worker", now=clock.now())
        second = service.handle(request(), operation, "worker", now=clock.now())
        self.assertEqual(first.action, "EXECUTED")
        self.assertEqual(second.action, "REPLAY_SUCCEEDED")
        self.assertTrue(second.response.cached)
        self.assertEqual(calls, 1)
        self.assertEqual(effects.physical_effect_count, 1)
        self.assertEqual(effects.duplicate_physical_effects, 0)

    def test_crash_after_effect_recovers_with_stable_token(self) -> None:
        effects = IdempotentEffectLog()
        store = ClusterStore("test")
        clock = VirtualClock()
        service = IdempotencyService(store, effects, clock, lease_seconds=1)
        req = request(7)

        with self.assertRaises(WorkerCrash):
            service.handle(
                req, lambda: b"done", "crashed", now=clock.now(),
                crash_after_effect=True,
            )
        self.assertEqual(effects.physical_effect_count, 1)
        clock.advance(2)
        recovered = service.handle(req, lambda: b"done", "recovery", now=clock.now())
        replay = service.handle(req, lambda: b"done", "recovery", now=clock.now())
        self.assertEqual(recovered.action, "EXECUTED")
        self.assertEqual(replay.action, "REPLAY_SUCCEEDED")
        self.assertEqual(effects.physical_effect_count, 1)
        self.assertEqual(effects.duplicate_physical_effects, 0)
        self.assertGreaterEqual(effects.downstream_dedup_hits, 1)

    def test_concurrent_claim_waits_then_replays(self) -> None:
        service = IdempotencyService(ClusterStore("test"), IdempotentEffectLog(), VirtualClock())
        req = request(9)
        first = service.claim_request(req, "a", now=0.0)
        second = service.claim_request(req, "b", now=0.1)
        self.assertEqual(second.action, "WAIT_IN_FLIGHT")
        service.complete_success(
            first.record,
            ResponseSnapshot(200, b"done"),
            now=0.2,
        )
        replay = service.claim_request(req, "b", now=0.3)
        self.assertEqual(replay.action, "REPLAY_SUCCEEDED")

    def test_full_correctness_scenario_passes(self) -> None:
        report = run_correctness_scenarios()
        self.assertTrue(report.passed)
        self.assertEqual(report.duplicate_physical_effects, 0)
        self.assertEqual(report.physical_effects, report.succeeded_records)
        self.assertGreater(report.terminal_replays, 0)


class SloModelTests(unittest.TestCase):
    def test_full_scale_migration_meets_time_and_storage(self) -> None:
        report = simulate_shard_wave(MigrationConfig())
        self.assertTrue(report.time_within_budget)
        self.assertTrue(report.storage_within_budget)
        self.assertLessEqual(report.elapsed_seconds, 1800)
        self.assertLessEqual(report.peak_extra_storage_ratio, 0.20)
        self.assertEqual(report.copied_keys, 100_000_000)
        self.assertEqual(report.checksum_mismatches, 0)

    def test_cutover_and_latency_budgets(self) -> None:
        cutover = simulate_global_cutover()
        latency = simulate_added_latency()
        self.assertTrue(cutover.passed)
        self.assertLessEqual(cutover.total_ms, 5_000)
        self.assertTrue(latency.passed)
        self.assertLessEqual(latency.max_ms, 30)
        self.assertLessEqual(latency.p99_ms, 30)


if __name__ == "__main__":
    unittest.main()
