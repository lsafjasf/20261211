"""Acceptance tests for the published latency, scan, and space budgets."""

from __future__ import annotations

import os
import random
import time
import unittest

from sparse_index import KeyInFaultySegmentError, SparseIndexReader
from sparse_index.baseline import flat_entries_from_loaded
from sparse_index.reader import scan_data_file

from .helpers import Dataset

# Contracts copied from the task statement; keep them explicit in one place.
P99_LATENCY_MS = 100.0
MAX_SCAN_OVERHEAD = 0.15
MAX_INDEX_SIZE_RATIO = 0.05

RECORD_COUNT = 200_000
RECORDS_PER_BLOCK = 64
SAMPLE_SIZE = 5_000


class BudgetTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls) -> None:
        cls.dataset = Dataset(RECORD_COUNT, records_per_block=RECORDS_PER_BLOCK)
        cls.reader = SparseIndexReader(
            cls.dataset.data_path, cls.dataset.index_path
        )
        cls.loaded = cls.reader.index

    @classmethod
    def tearDownClass(cls) -> None:
        cls.dataset.close()

    def test_index_footprint_under_5_percent(self) -> None:
        data_size = os.path.getsize(self.dataset.data_path)
        index_size = os.path.getsize(self.dataset.index_path)
        ratio = index_size / data_size
        self.assertLess(ratio, MAX_INDEX_SIZE_RATIO)

    def test_p99_lookup_latency_under_100ms(self) -> None:
        rng = random.Random(42)
        samples = rng.sample(range(RECORD_COUNT), SAMPLE_SIZE)
        latencies_ms: list[float] = []
        for index in samples:
            key = self.dataset.records[index][0]
            start = time.perf_counter()
            outcome = self.reader.get(key)
            elapsed = (time.perf_counter() - start) * 1_000.0
            latencies_ms.append(elapsed)
            self.assertTrue(outcome.found)
        latencies_ms.sort()
        p99 = latencies_ms[int(0.99 * len(latencies_ms)) - 1]
        self.assertLess(p99, P99_LATENCY_MS)

    def test_scan_volume_overhead_under_15_percent(self) -> None:
        flat = flat_entries_from_loaded(self.loaded)
        rng = random.Random(7)
        samples = rng.sample(range(RECORD_COUNT), SAMPLE_SIZE)
        multi_scanned = 0
        flat_scanned = 0
        for index in samples:
            key = self.dataset.records[index][0]
            self.reader.get(key)
            multi_scanned += self.reader.index.entries_scanned
            flat.locate(key)
            flat_scanned += flat.entries_scanned
        overhead = multi_scanned / flat_scanned - 1.0
        self.assertLessEqual(overhead, MAX_SCAN_OVERHEAD)

    def test_healthy_block_hit_rate_is_100_percent(self) -> None:
        rng = random.Random(11)
        samples = rng.sample(range(RECORD_COUNT), SAMPLE_SIZE)
        hits = 0
        for index in samples:
            key, expected = self.dataset.records[index]
            outcome = self.reader.get(key)
            if outcome.found and outcome.value == expected:
                hits += 1
        self.assertEqual(hits, SAMPLE_SIZE)


class FaultLocalizationAccuracyTests(unittest.TestCase):
    def test_each_faulty_key_is_mapped_to_the_exact_block(self) -> None:
        dataset = Dataset(10_000, records_per_block=RECORDS_PER_BLOCK)
        try:
            faulty_blocks = [5, 42, 100]
            for block_id in faulty_blocks:
                dataset.flip_byte(dataset.block_offset(block_id) + 40)

            scan = scan_data_file(dataset.data_path)
            detected = {fault.block_id for fault in scan.faults}
            self.assertEqual(detected, set(faulty_blocks))

            reader = SparseIndexReader(dataset.data_path, dataset.index_path)
            faulty_keys = 0
            correctly_localized = 0
            healthy_hits = 0
            for index, (key, value) in enumerate(dataset.records):
                block_id = index // RECORDS_PER_BLOCK
                if block_id in faulty_blocks:
                    faulty_keys += 1
                    with self.assertRaises(KeyInFaultySegmentError) as ctx:
                        reader.get(key)
                    if ctx.exception.fault.block_id == block_id:
                        correctly_localized += 1
                else:
                    outcome = reader.get(key)
                    if outcome.found and outcome.value == value:
                        healthy_hits += 1

            self.assertEqual(faulty_keys, len(faulty_blocks) * RECORDS_PER_BLOCK)
            self.assertEqual(correctly_localized, faulty_keys)
            self.assertEqual(
                healthy_hits,
                10_000 - len(faulty_blocks) * RECORDS_PER_BLOCK,
            )
        finally:
            dataset.close()


if __name__ == "__main__":
    unittest.main()
