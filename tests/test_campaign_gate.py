from __future__ import annotations

import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

from sim.evaluate import all_checks_passed, run_detection_campaign

ROOT = Path(__file__).resolve().parents[1]


class CampaignGateTests(unittest.TestCase):
    def test_small_campaign_meets_all_thresholds(self) -> None:
        report = run_detection_campaign(
            repeat_count=8,
            single_count=4,
            healthy_count=8,
            baseline_compare_count=2,
        )
        self.assertTrue(all_checks_passed(report), msg=json.dumps(report["checks"], ensure_ascii=False, indent=2))
        metrics = report["metrics"]
        self.assertEqual(metrics["recall"], 1.0)
        self.assertEqual(metrics["wrong_attribution"], 0)
        self.assertEqual(metrics["healthy_false_positives"], 0)
        self.assertLessEqual(metrics["activation_delay_max_ms"], 5_000.0)
        self.assertLess(metrics["healthy_protected_p99_max_ms"], 120.0)
        self.assertLessEqual(metrics["isolated_delay_max_ms"], 200.0)

    def test_cli_quick_gate_writes_pass_report(self) -> None:
        with tempfile.TemporaryDirectory() as directory:
            report_path = Path(directory) / "report.json"
            completed = subprocess.run(
                [
                    sys.executable,
                    str(ROOT / "run_slo_check.py"),
                    "--quick",
                    "--report",
                    str(report_path),
                ],
                cwd=ROOT,
                text=True,
                capture_output=True,
                timeout=60,
                check=False,
            )
            self.assertEqual(completed.returncode, 0, msg=completed.stdout + completed.stderr)
            report = json.loads(report_path.read_text(encoding="utf-8"))
            self.assertTrue(all_checks_passed(report))
            self.assertIn("PASS", completed.stdout)


if __name__ == "__main__":
    unittest.main()
