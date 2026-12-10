from __future__ import annotations

import tempfile
import unittest
from pathlib import Path

from lsmguard import BudgetExceededError, EngineOptions, LSMEngine
from lsmguard.sstable import summary_path_for

from tests.helpers import corrupt_summary_copy


class SLOTests(unittest.TestCase):
    def setUp(self) -> None:
        self._temp = tempfile.TemporaryDirectory()
        self.root = Path(self._temp.name)
        self.data_path = self.root / "sst-0000000000000001.sst"
        self.count = 20_000

    def tearDown(self) -> None:
        self._temp.cleanup()

    def _build(self, *, block_size: int, count: int | None = None) -> None:
        count = self.count if count is None else count
        engine = LSMEngine(
            self.root,
            EngineOptions(auto_repair=False, block_size=block_size),
        )
        engine.bulk_load(
            (
                (
                    f"key-{index:08d}".encode(),
                    f"value-{index:08d}-".encode() + b"x" * 32,
                )
                for index in range(count)
            )
        )
        engine.close()

    def _query_all(self, engine: LSMEngine, count: int | None = None) -> int:
        count = self.count if count is None else count
        missing = 0
        for index in range(count):
            expected = f"value-{index:08d}-".encode() + b"x" * 32
            if engine.get(f"key-{index:08d}".encode()) != expected:
                missing += 1
        return missing

    def test_healthy_summary_hit_rate_and_p99(self) -> None:
        self._build(block_size=16 * 1024)
        engine = LSMEngine(
            self.root,
            EngineOptions(auto_repair=False, block_size=16 * 1024),
        )
        self.assertEqual(self._query_all(engine), 0)
        stats = engine.stats()
        self.assertEqual(stats["healthy_summary_hit_rate"], 1.0)
        self.assertEqual(stats["existing_summary_positive_rate"], 1.0)
        self.assertEqual(stats["summary_route_rate"], 1.0)
        self.assertEqual(stats["counters"]["existing_fallback_hits"], 0)
        self.assertLessEqual(stats["latency"]["p99_ms"], 120.0)
        engine.close()

    def test_double_copy_corruption_fallback_p99(self) -> None:
        self._build(block_size=16 * 1024)
        corrupt_summary_copy(self.data_path, "A", relative_offset=16)
        corrupt_summary_copy(self.data_path, "B", relative_offset=16)

        engine = LSMEngine(
            self.root,
            EngineOptions(auto_repair=False, block_size=16 * 1024),
        )
        self.assertEqual(self._query_all(engine), 0)
        stats = engine.stats()
        self.assertEqual(stats["counters"]["existing_fallback_hits"], self.count)
        self.assertLessEqual(stats["latency"]["p99_ms"], 120.0)
        engine.close()

    def test_summary_space_stays_within_fifteen_percent(self) -> None:
        self._build(block_size=16 * 1024, count=5000)
        data_bytes = self.data_path.stat().st_size
        summary_bytes = summary_path_for(self.data_path).stat().st_size
        self.assertLessEqual(summary_bytes / data_bytes, 0.15)

    def test_short_zero_length_values_also_fit_space_budget(self) -> None:
        engine = LSMEngine(
            self.root,
            EngineOptions(auto_repair=False, block_size=8192),
        )
        engine.bulk_load((index.to_bytes(8, "big"), b"") for index in range(5000))
        engine.close()
        data_bytes = self.data_path.stat().st_size
        summary_bytes = summary_path_for(self.data_path).stat().st_size
        self.assertLessEqual(summary_bytes / data_bytes, 0.15)

    def test_read_budget_fails_closed_instead_of_returning_missing(self) -> None:
        self._build(block_size=4096, count=200)
        options = EngineOptions(
            auto_repair=False,
            block_size=4096,
            read_memory_limit=1500,
        )
        engine = LSMEngine(self.root, options)
        with self.assertRaises(BudgetExceededError):
            engine.get(b"key-00000000")
        stats = engine.stats()
        self.assertLessEqual(stats["read_memory"]["peak_bytes"], 1500)
        self.assertLessEqual(
            stats["read_memory"]["inflight_bytes"],
            stats["read_memory"]["limit_bytes"],
        )
        engine.close()

    def test_throttled_rebuild_meets_cpu_and_space_budgets(self) -> None:
        self._build(block_size=8192, count=5000)
        corrupt_summary_copy(self.data_path, "A", relative_offset=8)
        corrupt_summary_copy(self.data_path, "B", relative_offset=8)
        engine = LSMEngine(
            self.root,
            EngineOptions(
                auto_repair=False,
                block_size=8192,
                repair_cpu_ratio=0.18,
            ),
        )
        report = engine.rebuild_all_summaries(cpu_ratio=0.18)[0]
        self.assertEqual(report["status"], "healthy")
        self.assertLessEqual(report["cpu_fraction"], 0.25)
        self.assertLessEqual(
            report["summary_bytes"] / self.data_path.stat().st_size, 0.15
        )
        engine.close()


if __name__ == "__main__":
    unittest.main()
