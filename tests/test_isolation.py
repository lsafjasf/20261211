from __future__ import annotations

import threading
import unittest

from lockguard.isolation import IsolationConfig, IsolationController
from lockguard.model import IsolationState


class IsolationControllerTests(unittest.TestCase):
    def test_inactive_path_has_zero_delay(self) -> None:
        controller = IsolationController(IsolationConfig())
        admission = controller.admit("path:/api/healthy", 1_000.0)
        self.assertFalse(admission.isolated)
        self.assertEqual(admission.delay_ms, 0.0)
        self.assertEqual(admission.state, IsolationState.HEALTHY)

    def test_activation_is_immediate_and_delay_is_bounded(self) -> None:
        controller = IsolationController(
            IsolationConfig(max_delay_ms=200.0, target_interval_ms=200.0)
        )
        controller.activate("path:/api/report", 10_000.0, score=2.0, reason="test")

        delays = []
        for _ in range(40):
            admission = controller.admit("path:/api/report", 10_000.0)
            self.assertTrue(admission.isolated)
            self.assertLessEqual(admission.delay_ms, 200.0)
            delays.append(admission.delay_ms)

        self.assertEqual(delays[0], 0.0)
        self.assertIn(200.0, delays)
        stats = controller.delay_stats("path:/api/report")["path:/api/report"]
        self.assertEqual(stats["admissions"], 40)
        self.assertLessEqual(stats["delay_max_ms"], 200.0)
        self.assertEqual(controller.activation_events[0]["path"], "path:/api/report")

    def test_ttl_expires_and_release_removes_path(self) -> None:
        controller = IsolationController(IsolationConfig(default_ttl_ms=100.0))
        controller.activate("path:/api/report", 0.0, ttl_ms=100.0)
        self.assertTrue(controller.is_isolated("path:/api/report", 99.0))
        self.assertFalse(controller.is_isolated("path:/api/report", 100.0))

        controller.activate("path:/api/order", 0.0)
        self.assertTrue(controller.release("path:/api/order", 10.0))
        self.assertFalse(controller.is_isolated("path:/api/order", 10.0))
        self.assertFalse(controller.release("path:/api/order", 10.0))

    def test_concurrent_admissions_are_safe_and_bounded(self) -> None:
        controller = IsolationController(
            IsolationConfig(max_delay_ms=200.0, target_interval_ms=80.0)
        )
        controller.activate("path:/api/report", 0.0)
        errors: list[BaseException] = []

        def worker() -> None:
            try:
                for _ in range(100):
                    admission = controller.admit("path:/api/report", 0.0)
                    self.assertLessEqual(admission.delay_ms, 200.0)
            except BaseException as error:  # pragma: no cover - reported by test
                errors.append(error)

        threads = [threading.Thread(target=worker) for _ in range(20)]
        for thread in threads:
            thread.start()
        for thread in threads:
            thread.join()

        self.assertFalse(errors)
        stats = controller.delay_stats("path:/api/report")["path:/api/report"]
        self.assertEqual(stats["admissions"], 2_000)


if __name__ == "__main__":
    unittest.main()
