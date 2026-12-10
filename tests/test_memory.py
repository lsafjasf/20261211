import unittest

from load_shed.levels import Level
from load_shed.memory import MemoryMonitor


class MemoryMonitorTest(unittest.TestCase):
    def setUp(self) -> None:
        self.samples = iter([])
        self.monitor = MemoryMonitor(
            rss_limit_bytes=1000,
            sampler=lambda: next(self.samples),
            confirm_ticks=2,
        )

    def test_escalation_requires_consecutive_confirmations(self) -> None:
        self.samples = iter([750, 600, 750, 750, 850, 850])
        levels = [self.monitor.sample() for _ in range(6)]
        self.assertEqual(levels[:3], [Level.NORMAL, Level.NORMAL, Level.NORMAL])
        self.assertEqual(levels[3], Level.ELEVATED)
        self.assertEqual(levels[5], Level.HIGH)

    def test_hysteresis_exit_threshold_below_entry(self) -> None:
        self.samples = iter([750, 750, 700, 700, 640, 640])
        for _ in range(2):
            self.monitor.sample()
        self.assertEqual(self.monitor.level, Level.ELEVATED)
        # 70% is the entry threshold; below 65% (exit) is needed to leave.
        self.monitor.sample()
        self.monitor.sample()
        self.assertEqual(self.monitor.level, Level.ELEVATED)
        self.monitor.sample()
        self.monitor.sample()
        self.assertEqual(self.monitor.level, Level.NORMAL)

    def test_invalid_configuration_rejected(self) -> None:
        with self.assertRaises(ValueError):
            MemoryMonitor(0)
        with self.assertRaises(ValueError):
            MemoryMonitor(1000, enter_thresholds=(0.9, 0.5, 0.95))
