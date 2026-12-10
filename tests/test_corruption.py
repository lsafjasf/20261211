from __future__ import annotations

import tempfile
import unittest
from pathlib import Path

from lsmguard import DataCorruptionError, EngineOptions, LSMEngine
from lsmguard.sstable import summary_path_for

from tests.helpers import (
    corrupt_data_payload,
    corrupt_summary_copy,
    corrupt_summary_header,
)


class SummaryCorruptionTests(unittest.TestCase):
    def setUp(self) -> None:
        self._temp = tempfile.TemporaryDirectory()
        self.root = Path(self._temp.name)
        self.options = EngineOptions(auto_repair=False, block_size=8192)
        self.data_path = self.root / "sst-0000000000000001.sst"
        self.count = 5000

    def tearDown(self) -> None:
        self._temp.cleanup()

    def _build(self) -> None:
        engine = LSMEngine(self.root, self.options)
        engine.bulk_load(
            (
                (f"key-{index:06d}".encode(), f"value-{index:04d}".encode())
                for index in range(self.count)
            )
        )
        engine.close()

    def _assert_all_present(self, engine: LSMEngine) -> None:
        missing = [
            index
            for index in range(self.count)
            if engine.get(f"key-{index:06d}".encode())
            != f"value-{index:04d}".encode()
        ]
        self.assertEqual(missing, [], f"false negatives: {missing[:10]}")

    def test_one_damaged_copy_uses_the_other_copy(self) -> None:
        self._build()
        corrupt_summary_copy(self.data_path, "A", relative_offset=8)

        engine = LSMEngine(self.root, self.options)
        table = engine.stats()["tables"][0]
        self.assertEqual(table["summary_status"], "degraded")
        self.assertEqual(table["summary_copy"], "B")
        self._assert_all_present(engine)
        stats = engine.stats()
        self.assertEqual(stats["counters"]["existing_fallback_hits"], 0)
        self.assertEqual(stats["healthy_summary_hit_rate"], 1.0)
        engine.close()

    def test_both_copies_damaged_never_report_existing_key_missing(self) -> None:
        self._build()
        corrupt_summary_copy(self.data_path, "A", relative_offset=32)
        corrupt_summary_copy(self.data_path, "B", relative_offset=64)

        engine = LSMEngine(self.root, self.options)
        self.assertEqual(engine.stats()["tables"][0]["summary_status"], "unavailable")
        self._assert_all_present(engine)
        stats = engine.stats()
        self.assertEqual(stats["counters"]["existing_fallback_hits"], self.count)
        engine.close()

    def test_damaged_summary_header_falls_back_to_authoritative_blocks(self) -> None:
        self._build()
        corrupt_summary_header(self.data_path)

        engine = LSMEngine(self.root, self.options)
        self.assertEqual(engine.stats()["tables"][0]["summary_status"], "unavailable")
        self._assert_all_present(engine)
        engine.close()

    def test_missing_and_truncated_summaries_fall_back(self) -> None:
        self._build()
        summary = summary_path_for(self.data_path)
        summary.unlink()

        engine = LSMEngine(self.root, self.options)
        self._assert_all_present(engine)
        engine.close()

        summary.write_bytes(b"LSMSUMF2")
        engine = LSMEngine(self.root, self.options)
        self._assert_all_present(engine)
        engine.close()

    def test_rebuild_restores_both_copies_and_all_keys(self) -> None:
        self._build()
        corrupt_summary_copy(self.data_path, "A", relative_offset=8)
        corrupt_summary_copy(self.data_path, "B", relative_offset=8)
        engine = LSMEngine(self.root, self.options)
        self._assert_all_present(engine)

        report = engine.rebuild_all_summaries(cpu_ratio=1.0)
        self.assertEqual(report[0]["status"], "healthy")
        self.assertEqual(engine.stats()["tables"][0]["summary_copy"], "A")
        engine.reset_metrics()
        self._assert_all_present(engine)
        self.assertEqual(engine.stats()["healthy_summary_hit_rate"], 1.0)
        engine.close()

        engine = LSMEngine(self.root, self.options)
        self.assertEqual(engine.stats()["tables"][0]["summary_status"], "healthy")
        self._assert_all_present(engine)
        engine.close()

    def test_data_corruption_raises_instead_of_missing(self) -> None:
        options = EngineOptions(auto_repair=False, block_size=4096)
        engine = LSMEngine(self.root, options)
        engine.bulk_load(
            (f"k{index:05d}".encode(), b"x" * 40) for index in range(200)
        )
        engine.close()
        corrupt_data_payload(self.data_path)

        engine = LSMEngine(self.root, options)
        with self.assertRaises(DataCorruptionError):
            engine.get(b"k00000")
        engine.close()

    def test_auto_repair_thread_heals_a_degraded_summary(self) -> None:
        self._build()
        corrupt_summary_copy(self.data_path, "A", relative_offset=8)
        corrupt_summary_copy(self.data_path, "B", relative_offset=8)
        options = EngineOptions(
            auto_repair=True,
            repair_cpu_ratio=1.0,
            block_size=8192,
        )
        engine = LSMEngine(self.root, options)
        self.assertTrue(engine.wait_for_repairs(timeout=20.0))
        self.assertEqual(engine.stats()["tables"][0]["summary_status"], "healthy")
        self._assert_all_present(engine)
        engine.close()


if __name__ == "__main__":
    unittest.main()
