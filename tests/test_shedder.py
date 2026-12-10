import random
import unittest

from load_shed.levels import Level, Priority
from load_shed.shedder import TieredShedder


class TieredShedderTest(unittest.TestCase):
    def test_critical_traffic_never_shed(self) -> None:
        shedder = TieredShedder(rng=random.Random(1))
        for level in Level:
            for _ in range(1000):
                self.assertTrue(shedder.admit(Priority.CRITICAL, level))
        self.assertEqual(shedder.rejected[Priority.CRITICAL], 0)

    def test_low_priority_floor_at_critical(self) -> None:
        shedder = TieredShedder(rng=random.Random(2))
        admitted = sum(
            shedder.admit(Priority.LOW, Level.CRITICAL) for _ in range(10_000)
        )
        self.assertGreaterEqual(admitted / 10_000, 0.40)

    def test_cooldown_reaches_eighty_percent_within_two_seconds(self) -> None:
        ticks = []
        shedder = TieredShedder(clock=lambda: ticks[-1] if ticks else 0.0)
        shedder.on_level(Level.CRITICAL)
        shedder.on_level(Level.NORMAL)
        samples = []
        for second in (0.0, 0.5, 1.0, 1.5, 2.0, 5.0, 9.0, 10.0):
            ticks.append(second)
            samples.append(shedder.recovery_factor())
        self.assertEqual(samples[0], 0.0)
        self.assertAlmostEqual(samples[2], 0.5)
        self.assertEqual(samples[4], 1.0)
        self.assertEqual(samples[-1], 1.0)

    def test_recovery_scales_non_critical_admission(self) -> None:
        ticks = [0.0]
        shedder = TieredShedder(rng=random.Random(3), clock=lambda: ticks[-1])
        shedder.on_level(Level.HIGH)
        shedder.on_level(Level.NORMAL)
        ticks.append(1.0)  # halfway through the 2s ramp -> factor 0.5
        admitted = sum(
            shedder.admit(Priority.NORMAL, Level.NORMAL) for _ in range(4000)
        )
        self.assertAlmostEqual(admitted / 4000, 0.5, delta=0.05)


if __name__ == "__main__":
    unittest.main()
