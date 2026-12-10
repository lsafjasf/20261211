import unittest
from dataclasses import replace

from tools import migration_guard as guard


def make_request(
    *,
    job_id: str = "job-1",
    key: str = "op-1",
    units: int = 1,
    version: int = 0,
    epoch: int = 1,
) -> guard.CommitRequest:
    return guard.CommitRequest(
        job_id=job_id,
        run_id="run-1",
        state="running",
        completed_units=units,
        progress_digest=f"digest:{units}",
        idempotency_key=key,
        owner_epoch=epoch,
        expected_state_version=version,
    )


class StateStoreTest(unittest.TestCase):
    def test_duplicate_key_returns_original_result(self) -> None:
        store = guard.StateStore("a")
        first = store.commit(make_request(units=1))
        seq_after_first = store.last_seq
        duplicate = store.commit(make_request(units=2))

        self.assertEqual(first.status, "COMMITTED")
        self.assertEqual(duplicate.status, "DEDUP")
        self.assertFalse(duplicate.executed)
        self.assertEqual(duplicate.record, first.record)
        self.assertEqual(store.last_seq, seq_after_first)

    def test_progress_regression_is_rejected_without_wal_append(self) -> None:
        store = guard.StateStore("a")
        store.commit(make_request(units=1))
        with self.assertRaises(guard.ProgressRegressionError):
            store.commit(make_request(key="op-2", units=0, version=1))
        self.assertEqual(store.last_seq, 1)
        self.assertEqual(store.record("job-1").completed_units, 1)
        self.assertEqual(store.rejected_regressions, 1)

    def test_stale_epoch_is_fenced(self) -> None:
        store = guard.StateStore("a", owner_epoch=2)
        with self.assertRaises(guard.FencedError):
            store.commit(make_request(epoch=1))
        self.assertEqual(store.last_seq, 0)
        self.assertEqual(store.rejected_fenced, 1)

    def test_sealed_store_rejects_commit(self) -> None:
        store = guard.StateStore("a")
        store.seal()
        with self.assertRaises(guard.FencedError):
            store.commit(make_request())
        self.assertEqual(store.last_seq, 0)

    def test_wal_chain_rejects_tampered_record(self) -> None:
        source = guard.StateStore("a")
        source.commit(make_request())
        target = guard.StateStore("b")
        entry = source.entries_after(0)[0]
        bad = guard.WalEntry(
            seq=entry.seq,
            record=replace(entry.record, completed_units=999),
            idem_key=entry.idem_key,
            chain_hash=entry.chain_hash,
        )
        with self.assertRaises(guard.ConflictError):
            target.apply(bad)


class ScenarioTest(unittest.TestCase):
    def test_builtin_scenario_meets_all_gates(self) -> None:
        result = guard.run_scenario()
        gates = guard.evaluate_metrics(result["metrics"])

        self.assertTrue(all(gate.ok for gate in gates))
        self.assertEqual(result["metrics"]["duplicate_executions"], 0)
        self.assertEqual(result["metrics"]["progress_regressions"], 0)
        self.assertEqual(result["metrics"]["view_mismatches"], 0)
        self.assertEqual(result["metrics"]["failback_success_ratio"], 1.0)

    def test_gate_fails_on_each_hard_limit(self) -> None:
        baseline = guard.run_scenario()["metrics"]
        mutations = {
            "duplicate_executions": 1,
            "progress_regressions": 1,
            "view_mismatches": 1,
            "takeover_seconds": 20.01,
            "failback_success_ratio": 0.99,
            "bandwidth_ratio": 0.61,
            "temp_storage_ratio": 0.16,
            "commit_latency_p99_ms": 301.0,
        }
        for key, value in mutations.items():
            with self.subTest(key=key):
                metrics = dict(baseline)
                metrics[key] = value
                gates = guard.evaluate_metrics(metrics)
                failed = [gate for gate in gates if not gate.ok]
                self.assertTrue(failed)


if __name__ == "__main__":
    unittest.main()
