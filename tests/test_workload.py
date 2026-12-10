import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

from contract_negotiation.validation import run_validation
from contract_negotiation.workload import WorkloadConfig, run_workload, summarize_workload

ROOT = Path(__file__).resolve().parents[1]


class ConcurrentWorkloadTests(unittest.TestCase):
    def test_small_alternating_workload_has_zero_contract_failures(self) -> None:
        config = WorkloadConfig(
            routes=3,
            records_per_route=12,
            alternating_sessions=6,
            records_per_alternating_session=6,
        )
        report = run_workload(config)
        summary = summarize_workload(report)

        self.assertTrue(summary["passed"], msg=json.dumps(summary, indent=2))
        totals = summary["totals"]
        self.assertEqual(totals["route_errors"], 0)
        self.assertEqual(totals["missing_field_violations"], 0)
        self.assertEqual(totals["type_downgrade_violations"], 0)
        self.assertEqual(totals["unknown_extension_drops"], 0)
        self.assertEqual(totals["version_pinning_violations"], 0)
        self.assertEqual(totals["roundtrip_mismatches"], 0)
        self.assertEqual(totals["sent_records"], totals["received_frames"])
        self.assertEqual(totals["sent_records"], totals["valid_records"])
        self.assertEqual(totals["negotiations"], len(report.routes))
        self.assertLessEqual(
            summary["max_negotiation_seconds"],
            summary["negotiation_deadline_seconds"],
        )
        self.assertLessEqual(summary["payload_size"]["max_ratio"], 1.15)
        self.assertIn("v1", summary["version_route_counts"])
        self.assertIn("v2", summary["version_route_counts"])

    def test_validation_writes_passing_report(self) -> None:
        config = WorkloadConfig(
            routes=2,
            records_per_route=8,
            alternating_sessions=4,
            records_per_alternating_session=4,
        )
        with tempfile.TemporaryDirectory() as directory:
            output = Path(directory) / "report.json"
            report = run_validation(config=config, output_path=output)
            self.assertTrue(report["passed"])
            persisted = json.loads(output.read_text(encoding="utf-8"))
            self.assertTrue(persisted["passed"])
            self.assertEqual(len(persisted["checks"]), 5)

    def test_cli_gate_exits_zero(self) -> None:
        with tempfile.TemporaryDirectory() as directory:
            output = Path(directory) / "cli-report.json"
            completed = subprocess.run(
                [
                    sys.executable,
                    str(ROOT / "validate_slo.py"),
                    "--routes",
                    "2",
                    "--records",
                    "8",
                    "--alternating-sessions",
                    "4",
                    "--alternating-records",
                    "4",
                    "--output",
                    str(output),
                    "--quiet",
                ],
                cwd=ROOT,
                capture_output=True,
                text=True,
                timeout=30,
                check=False,
            )
            self.assertEqual(completed.returncode, 0, msg=completed.stderr)
            self.assertTrue(output.exists())


if __name__ == "__main__":
    unittest.main()
