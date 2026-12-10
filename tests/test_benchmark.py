import json
import unittest
from pathlib import Path

from benchmark import main


ROOT = Path(__file__).resolve().parents[1]
REPORT = ROOT / ".tmp" / "unit-benchmark.json"


class BenchmarkAcceptanceTests(unittest.TestCase):
    def test_small_cli_benchmark_passes_all_slo_gates(self) -> None:
        REPORT.parent.mkdir(parents=True, exist_ok=True)
        exit_code = main(
            [
                "--keys",
                "64",
                "--conflicts-per-kind",
                "4",
                "--samples",
                "128",
                "--seed",
                "20261211",
                "--report",
                str(REPORT),
            ]
        )
        self.assertEqual(exit_code, 0)
        report = json.loads(REPORT.read_text(encoding="utf-8"))
        self.assertTrue(report["overall_passed"])
        self.assertEqual(report["correctness"]["action_count"], 12)
        self.assertEqual(report["correctness"]["consistency_rate"], 1.0)
        self.assertEqual(report["healthy"]["misplanned"], 0)
        self.assertEqual(report["healthy"]["post_convergence_failures"], 0)
        self.assertLess(report["timing"]["lookup_latency_ms"]["p99"], 100.0)
        self.assertLess(report["resources"]["peak_rss_mib"], 512.0)
        self.assertEqual(report["engine_metrics"]["conflict_lookups"], 12)
        self.assertEqual(report["resources"]["worker"]["batches"], 1)


if __name__ == "__main__":
    unittest.main()
