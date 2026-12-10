import unittest
from pathlib import Path

from prefetch_runtime.engine import SimConfig, MessageConsumptionSimulation
from prefetch_runtime.gates import evaluate_benchmark_report, evaluate_metrics
import json


SHORT_PHASES = (
    ("normal", 0, 500, (5.0, 18.0)),
    ("high", 500, 8_000, (45.0, 88.0)),
    ("recovery", 8_000, 9_000, (5.0, 18.0)),
)


class SimulationSLOTests(unittest.TestCase):
    def test_adaptive_runtime_meets_core_contract(self) -> None:
        config = SimConfig(
            duration_ms=9_000,
            seed=42,
            policy="adaptive",
            initial_backlog=30_000,
            base_budget=1_000,
            worker_count=32,
            ack_loss_probability=0.0,
            phases=SHORT_PHASES,
        )
        simulation = MessageConsumptionSimulation(config)
        simulation.run()
        report = simulation.report()
        high = report["high"]
        control = report["control"]

        self.assertGreater(high["completed"], 5_000)
        self.assertLessEqual(high["delivery_p99_ms"], 120.0)
        self.assertLessEqual(high["rss_peak_bytes"], 384 * 1024 * 1024)
        self.assertEqual(control["high_target_min"], 300)
        self.assertGreaterEqual(control["target_reduction_vs_base"], 0.70)
        self.assertGreaterEqual(control["high_settled_reduction_vs_normal"], 0.70)
        self.assertLessEqual(control["high_settled_unacked_max"], 301)
        self.assertEqual(simulation.duplicate_deliveries, 0)

    def test_ack_loss_produces_redelivery_and_ledger_suppresses_it(self) -> None:
        phases = (("normal", 0, 3_000, (5.0, 20.0)),)
        config = SimConfig(
            duration_ms=3_000,
            seed=7,
            policy="adaptive",
            initial_backlog=20_000,
            base_budget=1_000,
            ack_loss_probability=0.01,
            phases=phases,
        )
        simulation = MessageConsumptionSimulation(config)
        simulation.run()

        self.assertGreater(simulation.duplicate_deliveries, 0)
        self.assertEqual(
            simulation.ledger.duplicate_seen,
            simulation.duplicate_deliveries,
        )
        overall_summary = simulation.metrics.window("overall").summary()
        duplicate_rate = overall_summary["duplicate_rate"]
        self.assertGreaterEqual(overall_summary["delivery_attempts"], 20_000)
        self.assertLess(duplicate_rate, 0.05)

    def test_arrival_generation_stops_at_configured_duration(self) -> None:
        phases = (("normal", 0, 1_000, (5.0, 10.0)),)
        config = SimConfig(
            duration_ms=1_000,
            seed=11,
            policy="adaptive",
            initial_backlog=0,
            input_rate_per_s=1_000.0,
            ack_loss_probability=0.0,
            phases=phases,
        )
        simulation = MessageConsumptionSimulation(config)
        simulation.run()
        overall = simulation.metrics.window("overall").summary()

        self.assertLessEqual(overall["delivery_attempts"], 1_001)
        self.assertEqual(len(simulation.broker_queue), 0)

    def test_committed_benchmark_report_passes_gate(self) -> None:
        report_path = Path(__file__).resolve().parents[1] / "reports" / "dynamic-prefetch-report.json"
        if not report_path.exists():
            self.skipTest("run python -m prefetch_runtime.benchmark to generate report")
        report = json.loads(report_path.read_text(encoding="utf-8"))
        checks = evaluate_benchmark_report(report)
        failed = [check.name for check in checks if not check.ok]
        self.assertEqual(failed, [])

    def test_metric_gate_rejects_violations(self) -> None:
        checks = evaluate_metrics({
            "delivery_p99_ms": 180.0,
            "rss_bytes": 512 * 1024 * 1024,
            "duplicate_delivery_rate": 0.001,
        })
        by_name = {check.name: check.ok for check in checks}
        self.assertFalse(by_name["delivery_p99_ms"])
        self.assertFalse(by_name["rss_bytes"])
        self.assertFalse(by_name["duplicate_delivery_rate"])


if __name__ == "__main__":
    unittest.main()
