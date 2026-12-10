from __future__ import annotations

import tempfile
import threading
import time
import unittest
from pathlib import Path

from lsmcompaction import (
    CancellationToken,
    JobState,
    LSMEngine,
    Record,
)
from lsmcompaction.acceptance import AcceptanceInputs, evaluate_acceptance
from lsmcompaction.merge import merge_records


def wait_until(predicate, timeout: float = 5.0) -> None:
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if predicate():
            return
        time.sleep(0.002)
    raise AssertionError("condition was not reached before timeout")


def records(prefix: str, count: int, seq_base: int, value: str = "v") -> list[Record]:
    return [
        Record(f"{prefix}{index:07d}", value, seq_base + index)
        for index in range(count)
    ]


class CompactionAcceptanceTests(unittest.TestCase):
    def setUp(self) -> None:
        self._temporary = tempfile.TemporaryDirectory()
        self.directory = Path(self._temporary.name)

    def tearDown(self) -> None:
        self._temporary.cleanup()

    def test_commit_is_atomic_and_reads_survive_retirement(self) -> None:
        engine = LSMEngine(self.directory, budget_bytes=8_000_000)
        first = engine.flush_pairs([("a", "old"), ("b", "one")])
        second = engine.flush_pairs([("a", "new"), ("c", "three")])
        before = sorted(engine.items().items())
        expected = {
            "a": "new",
            "b": "one",
            "c": "three",
        }
        errors: list[BaseException] = []
        stop = threading.Event()

        def reader() -> None:
            try:
                while not stop.is_set():
                    self.assertEqual(engine.items(), expected)
                    self.assertEqual(engine.get("a"), "new")
            except BaseException as exc:
                errors.append(exc)

        threads = [threading.Thread(target=reader) for _ in range(4)]
        for thread in threads:
            thread.start()
        result = engine.compact([first.table_id, second.table_id], timeout=5)
        stop.set()
        for thread in threads:
            thread.join(5)

        self.assertTrue(result.committed)
        self.assertEqual(before, sorted(expected.items()))
        self.assertEqual(engine.items(), expected)
        self.assertEqual(errors, [])
        self.assertEqual(engine.metrics_snapshot().read_errors, 0)
        self.assertEqual(engine.audit_artifacts(), [])

    def test_older_pinned_version_keeps_shared_inputs_alive(self) -> None:
        engine = LSMEngine(self.directory, budget_bytes=8_000_000)
        first = engine.flush([Record("a", "1", seq=1)])
        second = engine.flush([Record("b", "2", seq=2)])
        pinned = engine._pin()
        try:
            engine.flush([Record("c", "3", seq=3)])
            result = engine.compact(
                [first.table_id, second.table_id],
                timeout=5,
            )
            self.assertTrue(result.committed)
            self.assertTrue(first.path.exists())
            self.assertTrue(second.path.exists())
        finally:
            engine._unpin(pinned)
        self.assertFalse(first.path.exists())
        self.assertFalse(second.path.exists())
        self.assertEqual(engine.audit_artifacts(), [])

    def test_sequence_survives_manifest_reload(self) -> None:
        engine = LSMEngine(self.directory, budget_bytes=8_000_000)
        engine.flush_pairs([("key", "old")])
        reloaded = LSMEngine(self.directory, budget_bytes=8_000_000)
        reloaded.flush_pairs([("key", "new")])
        self.assertEqual(reloaded.get("key"), "new")
        self.assertEqual(reloaded.audit_artifacts(), [])

    def test_cancel_during_write_rolls_back_without_residue(self) -> None:
        engine = LSMEngine(
            self.directory,
            budget_bytes=30_000_000,
            check_every=32,
        )
        tables = [
            engine.flush(records(f"k{index}", 12_000, index * 1_000_000))
            for index in range(4)
        ]
        revision_before = engine.current_revision
        files_before = {path.stat().st_size for path in self.directory.glob("*.sst")}
        token = CancellationToken()
        job = engine.start_compaction(
            [table.table_id for table in tables],
            token=token,
            check_every=16,
        )
        wait_until(
            lambda: job._writer is not None and job._writer.bytes_written > 0
        )

        self.assertTrue(job.cancel("test"))
        result = job.wait(5)

        self.assertIs(result.status, JobState.CANCELLED)
        self.assertLessEqual(result.cleanup_seconds, 5.0)
        self.assertLessEqual(result.release_seconds, 5.0)
        self.assertEqual(engine.current_revision, revision_before)
        self.assertEqual(
            {path.stat().st_size for path in self.directory.glob("*.sst")},
            files_before,
        )
        self.assertEqual(engine.audit_artifacts(), [])
        self.assertEqual(engine.budget.active_tasks, 0)
        self.assertEqual(engine.budget.available_bytes, 30_000_000)

    def test_cancelled_task_returns_slot_to_queued_successor(self) -> None:
        engine = LSMEngine(
            self.directory,
            budget_bytes=120_000_000,
            max_concurrent_compactions=1,
            check_every=32,
        )
        tables = [
            engine.flush(
                records(f"k{index}", 8_000, index * 1_000_000, "x" * 80)
            )
            for index in range(8)
        ]
        first_ids = [table.table_id for table in tables[:4]]
        second_ids = [table.table_id for table in tables[4:]]
        first = engine.start_compaction(first_ids, check_every=16)
        wait_until(
            lambda: first._writer is not None
            and first._writer.bytes_written > 0
        )
        successor = engine.start_compaction(second_ids, check_every=64)
        wait_until(lambda: successor.state is JobState.RUNNING)

        cancelled_at = time.monotonic()
        self.assertTrue(first.cancel("yield to successor"))
        first_result = first.wait(5)
        successor_result = successor.wait(5)
        successor_elapsed = time.monotonic() - cancelled_at

        self.assertIs(first_result.status, JobState.CANCELLED)
        self.assertIs(successor_result.status, JobState.COMMITTED)
        self.assertLessEqual(first_result.release_seconds, 5.0)
        self.assertLessEqual(successor_elapsed, 5.0)
        self.assertEqual(engine.budget.active_tasks, 0)
        self.assertEqual(engine.audit_artifacts(), [])

    def test_cancel_and_commit_keep_concurrent_readers_error_free(self) -> None:
        engine = LSMEngine(
            self.directory,
            budget_bytes=40_000_000,
            check_every=64,
        )
        tables = [
            engine.flush(
                records(f"key{index:05d}", 5_000, index * 1_000_000, f"v{index}")
            )
            for index in range(4)
        ]
        expected = engine.items()
        errors: list[BaseException] = []
        stop = threading.Event()

        def reader() -> None:
            try:
                while not stop.is_set():
                    for key in ("key00000", "key02500", "key04999"):
                        engine.get(key)
                    snapshot = engine.items()
                    if snapshot != expected:
                        raise AssertionError("reader observed a partial version")
            except BaseException as exc:
                errors.append(exc)

        readers = [threading.Thread(target=reader) for _ in range(4)]
        for reader_thread in readers:
            reader_thread.start()
        token = CancellationToken()
        retiring = engine.start_compaction(
            [table.table_id for table in tables[:2]],
            token=token,
            check_every=8,
        )
        wait_until(
            lambda: retiring._writer is not None
            and retiring._writer.bytes_written > 0
        )
        retiring.cancel("reader safety test")
        retiring_result = retiring.wait(5)
        committed = engine.start_compaction(
            [table.table_id for table in tables],
            check_every=64,
        )
        committed_result = committed.wait(5)
        stop.set()
        for reader_thread in readers:
            reader_thread.join(5)

        self.assertIs(retiring_result.status, JobState.CANCELLED)
        self.assertIs(committed_result.status, JobState.COMMITTED)
        self.assertEqual(errors, [])
        self.assertEqual(engine.metrics_snapshot().read_errors, 0)
        self.assertEqual(engine.items(), expected)
        self.assertEqual(engine.audit_artifacts(), [])

    def test_bottommost_tombstone_compaction_commits_empty_output(self) -> None:
        engine = LSMEngine(self.directory, budget_bytes=8_000_000)
        old = engine.flush([Record("gone", "value", seq=1)], level=0)
        tombstone = engine.flush([Record.tombstone("gone", seq=2)], level=0)

        result = engine.compact(
            [old.table_id, tombstone.table_id],
            timeout=5,
        )

        self.assertTrue(result.committed)
        self.assertEqual(result.output_bytes, 0)
        self.assertIsNone(result.output_table_id)
        self.assertEqual(engine.table_ids(), ())
        self.assertIsNone(engine.get("gone"))
        self.assertEqual(engine.audit_artifacts(), [])

    def test_cancellation_polling_throughput_loss_within_15_percent(self) -> None:
        engine = LSMEngine(self.directory, budget_bytes=80_000_000)
        tables = [
            engine.flush(
                records(f"{index}-", 20_000, index * 1_000_000, "y" * 40)
            )
            for index in range(4)
        ]

        def elapsed(check_every: int) -> float:
            token = CancellationToken()
            started = time.perf_counter()
            count = sum(
                1
                for _ in merge_records(
                    tables,
                    token,
                    check_every=check_every,
                )
            )
            self.assertEqual(count, 80_000)
            return time.perf_counter() - started

        elapsed(100_000)
        baselines = sorted(elapsed(100_000) for _ in range(3))
        checked = sorted(elapsed(1) for _ in range(3))
        throughput_ratio = baselines[1] / checked[1]
        self.assertGreaterEqual(
            throughput_ratio,
            0.85,
            f"cancellation polling cost too much: {throughput_ratio:.3f}",
        )

    def test_disk_growth_is_bounded_and_acceptance_passes(self) -> None:
        engine = LSMEngine(self.directory, budget_bytes=40_000_000)
        tables = []
        for index in range(4):
            tables.append(
                engine.flush(
                    records(f"shared-{index % 2}-", 10_000, index * 1_000_000)
                )
            )
        result = engine.compact(
            [table.table_id for table in tables],
            timeout=5,
        )
        self.assertTrue(result.committed)
        growth = max(0.0, result.output_bytes / result.input_bytes - 1.0)
        self.assertLessEqual(growth, 0.10)
        inputs = engine.acceptance_inputs(
            throughput_ratio=0.86,
            result=result,
        )
        report = evaluate_acceptance(inputs)
        self.assertTrue(report.passed, report.as_dict())
        self.assertEqual(engine.audit_artifacts(), [])

    def test_acceptance_thresholds_are_exact(self) -> None:
        passing = AcceptanceInputs(
            active_read_errors=0,
            resource_release_seconds=5.0,
            half_product_residue=0,
            throughput_ratio=0.85,
            disk_growth_ratio=0.10,
        )
        self.assertTrue(evaluate_acceptance(passing).passed)
        failing = AcceptanceInputs(
            active_read_errors=1,
            resource_release_seconds=5.001,
            half_product_residue=1,
            throughput_ratio=0.849,
            disk_growth_ratio=0.101,
        )
        report = evaluate_acceptance(failing)
        self.assertFalse(report.passed)
        self.assertFalse(any(report.checks.values()))


if __name__ == "__main__":
    unittest.main()

