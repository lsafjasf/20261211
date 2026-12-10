import json
import shutil
import tempfile
import unittest
from pathlib import Path

from file_catalog_migration.demo import run_demo


class DemoSmokeTests(unittest.TestCase):
    def test_small_end_to_end_demo_passes_gate(self):
        workdir = Path(tempfile.mkdtemp(prefix="fc0039-demo-"))
        try:
            report = run_demo(
                workdir=str(workdir),
                catalog_items=5000,
                query_samples=100,
                cost_rounds=3,
                cost_ops_per_round=1000,
                write_fraction=0.01,
            )
            self.assertEqual(report["missing_metadata"], 0)
            self.assertEqual(report["path_mismatches"], 0)
            self.assertEqual(report["write_failures"], 0)
            self.assertEqual(report["dual_read_mismatches"], 0)
            self.assertTrue(report["verification_ok"])
            self.assertLessEqual(report["switch_seconds"], 12.0)
            self.assertLessEqual(report["query_p99_ms"], 200.0)
            self.assertLessEqual(report["dual_cost_ratio"], 1.15)
            self.assertLessEqual(report["temp_ratio"], 0.1)
            on_disk = json.loads((workdir / "report.json").read_text())
            self.assertEqual(on_disk["seeded_rows"], 5000)
        finally:
            shutil.rmtree(workdir, ignore_errors=True)


if __name__ == "__main__":
    unittest.main()
