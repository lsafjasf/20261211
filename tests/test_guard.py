from __future__ import annotations

import unittest

from lockguard import LockGuard, LockGuardConfig
from lockguard.detector import DetectorConfig
from lockguard.isolation import IsolationConfig
from lockguard.model import PathObservation


class LockGuardWiringTests(unittest.TestCase):
    def test_evaluate_activates_controller_and_admission_is_bounded(self) -> None:
        guard = LockGuard(
            LockGuardConfig(
                detector=DetectorConfig(
                    baseline_ready_ms=1_000.0,
                    window_ms=1_100.0,
                    min_window_samples=2,
                    confirmations=2,
                    root_score_min=0.85,
                ),
                isolation=IsolationConfig(max_delay_ms=200.0, target_interval_ms=200.0),
            )
        )
        for index in range(24):
            now = index * 40.0
            guard.record(PathObservation.create("path:/api/report", now, now + 6 + index % 5))
            guard.record(PathObservation.create("path:/api/read", now, now + 4 + index % 4))
        guard.detector.freeze_baseline(1_000.0)

        guard.record(
            PathObservation.create(
                "path:/api/report", 1_250.0, 1_455.0, queue_ms=4.0, handler_ms=201.0
            )
        )
        for index in range(6):
            arrival = 1_500.0 + index * 70.0
            guard.record(
                PathObservation.create(
                    "path:/api/report",
                    arrival,
                    arrival + 12.0 + index,
                    queue_ms=2.0,
                    handler_ms=10.0 + index,
                )
            )
        for index in range(12):
            arrival = 1_300.0 + index * 65.0
            guard.record(PathObservation.create("path:/api/read", arrival, arrival + 18 + index % 8))

        self.assertEqual(guard.evaluate(2_200.0), [])
        detections = guard.evaluate(2_450.0)
        self.assertEqual(len(detections), 1)
        self.assertTrue(guard.controller.is_isolated("path:/api/report", 2_450.0))
        admission = guard.before_request("path:/api/report", 2_450.0)
        self.assertTrue(admission.isolated)
        self.assertLessEqual(admission.delay_ms, 200.0)
        snapshot = guard.snapshot(2_450.0)
        self.assertIn("path:/api/report", snapshot["active_paths"])


if __name__ == "__main__":
    unittest.main()
