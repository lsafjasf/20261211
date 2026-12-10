from __future__ import annotations

import tempfile
import unittest
from pathlib import Path

from replica.benchmark import BenchmarkConfig
from replica.engine import Replica, SequenceGap, TableDiff
from replica.format import (
    DELETE,
    PUT,
    Event,
    FormatError,
    SnapshotMismatch,
    create_snapshot,
    load_snapshot,
    open_snapshot,
    open_wal,
    write_wal,
)
from replica.runner import run_benchmark


ROOT = Path(__file__).resolve().parents[1]
TEMP_ROOT = ROOT / ".work" / "tests"
TEMP_ROOT.mkdir(parents=True, exist_ok=True)


class SnapshotWalTests(unittest.TestCase):
    def setUp(self) -> None:
        self.temp = tempfile.TemporaryDirectory(dir=TEMP_ROOT)
        self.path = Path(self.temp.name)
        self.base_seq = 10
        self.rows = {
            f"k{index:03d}".encode(): f"value-{index:03d}".encode().ljust(96, b".")
            for index in range(8)
        }
        self.snapshot = create_snapshot(
            self.path / "snapshot.bin",
            self.rows.items(),
            snapshot_id="snap-test",
            base_seq=self.base_seq,
            key_count=len(self.rows),
        )

    def tearDown(self) -> None:
        self.temp.cleanup()

    def make_wal(self):
        first = [
            Event(self.base_seq + 1, PUT, b"k000", b"updated".ljust(96, b"!")),
            Event(self.base_seq + 2, PUT, b"k000", b"latest".ljust(96, b"#")),
            Event(self.base_seq + 3, DELETE, b"k001", None),
        ]
        second = [
            Event(self.base_seq + 4, PUT, b"k002", b"two".ljust(96, b"2")),
            Event(self.base_seq + 5, PUT, b"new", b"inserted".ljust(96, b"i")),
        ]
        return write_wal(
            self.path / "delta.wal",
            [first, second],
            snapshot_id=self.snapshot.snapshot_id,
            snapshot_sha256=self.snapshot.sha256,
            base_seq=self.snapshot.base_seq,
        )

    def load_replica(self) -> Replica:
        rows, info = load_snapshot(self.path / "snapshot.bin")
        return Replica.from_snapshot(rows, info)

    def test_catch_up_preserves_snapshot_and_applies_latest_values(self) -> None:
        replica = self.load_replica()
        wal = self.make_wal()
        report = replica.catch_up(open_wal(wal.path))
        self.assertEqual(report.frames, 2)
        self.assertEqual(report.events_applied, 5)
        self.assertEqual(replica.applied_seq, self.base_seq + 5)
        self.assertNotIn(b"k001", replica.pin().rows)
        self.assertEqual(replica.query(b"k000"), b"latest".ljust(96, b"#"))
        self.assertEqual(replica.query(b"new"), b"inserted".ljust(96, b"i"))

    def test_read_view_is_immutable_across_frame_switch(self) -> None:
        replica = self.load_replica()
        old_view = replica.pin()
        outcome = replica.apply_frame(
            [Event(self.base_seq + 1, PUT, b"k003", b"new-view".ljust(96, b"v"))]
        )
        self.assertEqual(outcome.applied_seq, self.base_seq + 1)
        self.assertEqual(old_view.get(b"k003"), self.rows[b"k003"])
        self.assertEqual(
            replica.pin().get(b"k003"), b"new-view".ljust(96, b"v")
        )
        self.assertEqual(len(old_view), len(replica.pin()))

    def test_redelivery_is_idempotent_and_resume_skips_old_frames(self) -> None:
        replica = self.load_replica()
        wal = self.make_wal()
        replica.catch_up(open_wal(wal.path))
        before = dict(replica.pin().rows)
        first_frame = next(open_wal(wal.path).iter_frames(include_redelivery=True))
        outcome = replica.apply_frame(first_frame.events)
        self.assertEqual(outcome.applied_events, 0)
        self.assertEqual(outcome.skipped_duplicates, 3)
        self.assertEqual(dict(replica.pin().rows), before)
        resumed = list(
            open_wal(wal.path).iter_frames(after_seq=self.base_seq + 3)
        )
        self.assertEqual(len(resumed), 1)
        self.assertEqual(resumed[0].first_seq, self.base_seq + 4)

    def test_anchor_mismatch_and_sequence_gap_are_rejected(self) -> None:
        wal = self.make_wal()
        with self.assertRaises(SnapshotMismatch):
            open_wal(wal.path, expected_snapshot_id="other")
        with self.assertRaises(SnapshotMismatch):
            open_wal(wal.path, expected_base_seq=self.base_seq + 1)
        with self.assertRaises(SnapshotMismatch):
            open_wal(wal.path, expected_snapshot_sha256="0" * 64)
        replica = self.load_replica()
        with self.assertRaises(SequenceGap):
            replica.apply_frame(
                [Event(self.base_seq + 2, PUT, b"k004", b"gap".ljust(96, b"g"))]
            )
        self.assertEqual(replica.applied_seq, self.base_seq)

    def test_table_diff_detects_stale_and_missing_rows(self) -> None:
        replica = self.load_replica()
        replica.apply_frame(
            [
                Event(self.base_seq + 1, PUT, b"k000", b"fresh".ljust(96, b"f")),
                Event(self.base_seq + 2, DELETE, b"k001", None),
            ]
        )
        diff = TableDiff.compare(
            {
                **self.rows,
                b"k000": b"stale".ljust(96, b"s"),
                b"k001": self.rows[b"k001"],
            },
            replica.pin().rows,
        )
        self.assertGreaterEqual(diff.stale_value_hits, 1)
        self.assertGreaterEqual(diff.missing_in_replica, 1)
        self.assertFalse(diff.identical)

    def test_duplicate_snapshot_keys_are_rejected(self) -> None:
        path = self.path / "duplicate.bin"
        records = [(b"same", b"a".ljust(96, b"a")), (b"same", b"b".ljust(96, b"b"))]
        create_snapshot(
            path,
            records,
            snapshot_id="duplicate",
            base_seq=1,
            key_count=2,
        )
        with self.assertRaises(FormatError):
            load_snapshot(path)
        self.assertEqual(open_snapshot(path).key_count, 2)


class RunnerTests(unittest.TestCase):
    def test_small_scenario_produces_consistent_report(self) -> None:
        config = BenchmarkConfig(
            initial_keys=2_000,
            update_events=800,
            churn_keys=1_000,
            delete_events=50,
            insert_events=100,
            batch_events=256,
            query_count=1_000,
            query_threads=4,
            hot_pool_size=500,
            contended_readers=2,
            contended_reads_per_thread=500,
        )
        with tempfile.TemporaryDirectory(dir=TEMP_ROOT) as directory:
            output = Path(directory) / "report.json"
            report = run_benchmark(config, output=output)
            result = report["result"]
            self.assertTrue(output.exists())
            self.assertEqual(result["metrics"]["duplicate_key_count"], 0)
            self.assertEqual(result["metrics"]["stale_value_hits"], 0)
            self.assertEqual(result["metrics"]["query_result_mismatches"], 0)
            self.assertEqual(result["metrics"]["table_divergences"], 0)
            self.assertTrue(result["metrics"]["redelivery_digest_unchanged"])
            self.assertTrue(result["metrics"]["second_replica_matches"])
            self.assertTrue(result["gates"]["gates"]["same_snapshot_pinned"])
            self.assertTrue(result["gates"]["gates"]["result_continuity"])


if __name__ == "__main__":
    unittest.main()
