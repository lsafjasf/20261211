"""Correctness tests for healthy files and locally isolated faulty segments."""

from __future__ import annotations
import unittest

from sparse_index import KeyInFaultySegmentError, SparseIndexReader
from sparse_index.index import (
    IndexMonotonicityError,
    LeafEntry,
    build_index,
    load_index,
)
from sparse_index.reader import scan_data_file

from .helpers import Dataset


class HealthyPathTests(unittest.TestCase):
    def setUp(self) -> None:
        self.dataset = Dataset(5_000, records_per_block=64)

    def tearDown(self) -> None:
        self.dataset.close()

    def test_every_record_is_found(self) -> None:
        reader = SparseIndexReader(
            self.dataset.data_path, self.dataset.index_path
        )
        for key, value in self.dataset.records:
            outcome = reader.get(key)
            self.assertTrue(outcome.found)
            self.assertEqual(outcome.value, value)

    def test_missing_keys_report_not_found(self) -> None:
        reader = SparseIndexReader(
            self.dataset.data_path, self.dataset.index_path
        )
        for key in (b"", b"aaa", b"key99999999", b"zzz"):
            self.assertFalse(reader.get(key).found)

    def test_scan_reports_no_faults(self) -> None:
        scan = scan_data_file(self.dataset.data_path)
        self.assertTrue(scan.healthy)
        self.assertEqual(scan.faults, [])


class MultiLevelIndexTests(unittest.TestCase):
    def test_two_level_tree_routes_correctly(self) -> None:
        dataset = Dataset(200_000, records_per_block=64)
        try:
            index = load_index(dataset.index_path)
            self.assertGreaterEqual(
                max(page.level for page in index.pages), 1
            )
            reader = SparseIndexReader(dataset.data_path, dataset.index_path)
            for i in (0, 63, 64, 100_000, 199_999):
                outcome = reader.get(dataset.records[i][0])
                self.assertEqual(outcome.value, dataset.records[i][1])
                self.assertEqual(outcome.pages_touched, 2)
        finally:
            dataset.close()

    def test_index_monotonicity_check_rejects_disordered_entries(self) -> None:
        good = [LeafEntry(f"k{i:04d}".encode(), i * 10, i) for i in range(20)]
        bad = list(good)
        bad[5], bad[6] = bad[6], bad[5]
        with self.assertRaises(IndexMonotonicityError):
            build_index(bad)


class CorruptionIsolationTests(unittest.TestCase):
    def test_crc_corruption_is_localized(self) -> None:
        dataset = Dataset(2_000, records_per_block=32)
        try:
            bad_block = 10
            dataset.flip_byte(dataset.block_offset(bad_block) + 40)
            scan = scan_data_file(dataset.data_path)
            self.assertEqual(len(scan.faults), 1)
            self.assertEqual(scan.faults[0].block_id, bad_block)

            reader = SparseIndexReader(dataset.data_path, dataset.index_path)
            healthy_hits = 0
            for index, (key, value) in enumerate(dataset.records):
                block_id = index // 32
                if block_id == bad_block:
                    with self.assertRaises(KeyInFaultySegmentError) as ctx:
                        reader.get(key)
                    self.assertEqual(ctx.exception.fault.block_id, bad_block)
                else:
                    outcome = reader.get(key)
                    self.assertTrue(outcome.found, index)
                    self.assertEqual(outcome.value, value)
                    healthy_hits += 1
            self.assertEqual(healthy_hits, 2_000 - 32)
        finally:
            dataset.close()

    def test_incomplete_tail_segment_only_affects_itself(self) -> None:
        dataset = Dataset(2_000, records_per_block=32)
        try:
            dataset.truncate_tail(37)
            scan = scan_data_file(dataset.data_path)
            self.assertEqual(len(scan.faults), 1)
            fault = scan.faults[0]
            self.assertIn("incomplete_segment", fault.reason)

            reader = SparseIndexReader(dataset.data_path, dataset.index_path)
            last_healthy = 2_000 - (2_000 % 32 or 32)
            for index in range(last_healthy):
                outcome = reader.get(dataset.records[index][0])
                self.assertTrue(outcome.found)

            for index in dataset.block_range(fault.block_id):
                with self.assertRaises(KeyInFaultySegmentError):
                    reader.get(dataset.records[index][0])
        finally:
            dataset.close()

    def test_in_block_monotonicity_violation_is_detected_and_isolated(self) -> None:
        dataset = Dataset(2_000, records_per_block=32)
        try:
            bad_block = 10
            start = bad_block * 32
            broken = list(dataset.records[start : start + 32])
            broken[0], broken[1] = broken[1], broken[0]
            dataset.rewrite_block(bad_block, broken)

            scan = scan_data_file(dataset.data_path)
            self.assertEqual(len(scan.faults), 1)
            self.assertEqual(scan.faults[0].reason, "MonotonicityViolationError")

            reader = SparseIndexReader(dataset.data_path, dataset.index_path)
            for index in list(range(start)) + list(range(start + 32, 2_000)):
                outcome = reader.get(dataset.records[index][0])
                self.assertTrue(outcome.found)
            # k321 was moved ahead of k320; the faulty interval starts at the
            # salvaged first key (k321) and ends at the next block's first key.
            # k320 sorts before the interval and remains readable elsewhere.
            with self.assertRaises(KeyInFaultySegmentError):
                reader.get(dataset.records[start + 1][0])
            # k320 sits before the faulty interval: no exception, and since
            # its only copy was in the quarantined block, it is not found.
            self.assertFalse(reader.get(dataset.records[start][0]).found)
        finally:
            dataset.close()


if __name__ == "__main__":
    unittest.main()
