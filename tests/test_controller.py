import unittest

from prefetch_runtime.controller import BudgetConfig, LatencyMode, PrefetchBudgetController


class PrefetchControllerTests(unittest.TestCase):
    def test_high_latency_contract_targets_thirty_percent(self) -> None:
        controller = PrefetchBudgetController(BudgetConfig(
            base_budget=1_000,
            min_budget=96,
            latency_low_ms=18.0,
            latency_high_ms=50.0,
            high_reduction_ratio=0.70,
            ewma_alpha=1.0,
            enter_samples=1,
            exit_samples=1,
        ))

        decision = controller.update(80.0)

        self.assertEqual(decision.target_budget, 300)
        self.assertAlmostEqual(decision.ratio, 0.30)
        self.assertEqual(decision.mode, LatencyMode.HIGH)
        self.assertTrue(decision.high_latency)

    def test_latency_mapping_is_continuous_between_thresholds(self) -> None:
        controller = PrefetchBudgetController(BudgetConfig(
            base_budget=1_000,
            latency_low_ms=18.0,
            latency_high_ms=50.0,
            high_reduction_ratio=0.70,
            ewma_alpha=1.0,
            enter_samples=10,
            exit_samples=10,
        ))

        decision = controller.update(34.0)

        self.assertEqual(decision.target_budget, 650)
        self.assertAlmostEqual(decision.ratio, 0.65)
        self.assertEqual(decision.mode, LatencyMode.NORMAL)

    def test_hysteresis_prevents_mode_flapping(self) -> None:
        controller = PrefetchBudgetController(BudgetConfig(
            base_budget=1_000,
            latency_low_ms=18.0,
            latency_high_ms=50.0,
            ewma_alpha=1.0,
            enter_samples=2,
            exit_samples=3,
        ))

        controller.update(60.0)
        self.assertEqual(controller.mode, LatencyMode.NORMAL)
        controller.update(60.0)
        self.assertEqual(controller.mode, LatencyMode.HIGH)

        controller.update(10.0)
        self.assertEqual(controller.mode, LatencyMode.HIGH)
        controller.update(10.0)
        self.assertEqual(controller.mode, LatencyMode.HIGH)
        controller.update(10.0)
        self.assertEqual(controller.mode, LatencyMode.NORMAL)

    def test_credits_never_negative(self) -> None:
        controller = PrefetchBudgetController()
        decision = controller.update(10.0)
        self.assertEqual(controller.credits(0, decision), decision.target_budget)
        self.assertEqual(controller.credits(decision.target_budget, decision), 0)
        self.assertEqual(controller.credits(decision.target_budget + 100, decision), 0)

    def test_memory_budget_can_clamp_latency_target(self) -> None:
        controller = PrefetchBudgetController(BudgetConfig(
            base_budget=1_000,
            memory_budget_bytes=100_000,
            metadata_bytes_per_message=256,
        ))

        decision = controller.update(10.0, average_message_bytes=100_000)

        self.assertTrue(decision.memory_limited)
        self.assertEqual(decision.target_budget, 96)

    def test_invalid_configuration_rejected(self) -> None:
        with self.assertRaises(ValueError):
            BudgetConfig(base_budget=0)
        with self.assertRaises(ValueError):
            BudgetConfig(latency_low_ms=80.0, latency_high_ms=50.0)


if __name__ == "__main__":
    unittest.main()
