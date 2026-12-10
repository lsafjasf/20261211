from __future__ import annotations

import unittest

from lockguard.detector import ContentionDetector, DetectorConfig
from lockguard.model import PathObservation


def _baseline(detector: ContentionDetector) -> None:
    for index in range(24):
        now = index * 40.0
        detector.observe(
            PathObservation.create("path:/api/audit", now, now + 8.0 + index % 7)
        )
        detector.observe(
            PathObservation.create("path:/api/read", now, now + 5.0 + index % 5)
        )
        detector.observe(
            PathObservation.create("path:/api/report", now, now + 6.0 + index % 5)
        )
    detector.freeze_baseline(1_000.0)


class DetectorTests(unittest.TestCase):
    def test_healthy_traffic_has_no_detection(self) -> None:
        config = DetectorConfig(
            baseline_ready_ms=1_000.0,
            window_ms=1_100.0,
            min_window_samples=2,
            confirmations=2,
        )
        detector = ContentionDetector(config)
        _baseline(detector)
        for tick in range(4, 20):
            now = 1_000.0 + tick * 250.0
            for index in range(5):
                arrival = now - 200.0 + index * 35.0
                detector.observe(
                    PathObservation.create(
                        "path:/api/audit", arrival, arrival + 6.0 + (index % 6)
                    )
                )
                detector.observe(
                    PathObservation.create(
                        "path:/api/read", arrival, arrival + 4.0 + (index % 4)
                    )
                )
            self.assertEqual(detector.evaluate(now), [])
        self.assertEqual(detector.detections, [])

    def test_moderate_intrinsic_long_hold_is_attributed(self) -> None:
        config = DetectorConfig(
            baseline_ready_ms=1_000.0,
            window_ms=1_100.0,
            min_window_samples=2,
            confirmations=2,
            root_score_min=0.85,
        )
        detector = ContentionDetector(config)
        _baseline(detector)

        detector.observe(
            PathObservation.create(
                "path:/api/audit", 1_250.0, 1_455.0, queue_ms=4.0, handler_ms=201.0
            )
        )
        for index in range(6):
            arrival = 1_500.0 + index * 70.0
            detector.observe(
                PathObservation.create(
                    "path:/api/audit",
                    arrival,
                    arrival + 12.0 + index,
                    queue_ms=2.0,
                    handler_ms=10.0 + index,
                )
            )
        for index in range(12):
            arrival = 1_300.0 + index * 65.0
            detector.observe(
                PathObservation.create(
                    "path:/api/read", arrival, arrival + 18.0 + index % 8
                )
            )

        self.assertEqual(detector.evaluate(2_200.0), [])
        detections = detector.evaluate(2_450.0)
        self.assertEqual(len(detections), 1)
        self.assertEqual(detections[0].path, "path:/api/audit")
        self.assertGreaterEqual(detections[0].confidence, 0.8)

    def test_end_to_end_only_repeated_contention_is_attributed(self) -> None:
        config = DetectorConfig(
            baseline_ready_ms=1_000.0,
            window_ms=1_000.0,
            min_window_samples=2,
            confirmations=2,
        )
        detector = ContentionDetector(config)
        _baseline(detector)
        for episode in range(4):
            start = 1_100.0 + episode * 650.0
            detector.observe(
                PathObservation.create("path:/api/report", start, start + 380.0)
            )
            for offset in range(3):
                arrival = start + 40.0 + offset * 90.0
                detector.observe(
                    PathObservation.create(
                        "path:/api/read", arrival, arrival + 180.0 + offset * 20.0
                    )
                )
            for offset in range(4):
                arrival = start + 20.0 + offset * 55.0
                detector.observe(
                    PathObservation.create(
                        "path:/api/report", arrival, arrival + 25.0
                    )
                )

        detections: list = []
        for now in range(2_200, 4_601, 250):
            detections.extend(detector.evaluate(float(now)))
        self.assertTrue(detections)
        self.assertEqual(detections[0].path, "path:/api/report")
        self.assertLessEqual(detections[0].detected_at_ms, 4_500.0)


if __name__ == "__main__":
    unittest.main()
