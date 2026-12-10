import unittest

from load_shed.evaluate import all_passed, evaluate
from load_shed.levels import Level, Priority
from load_shed.simulator import (
    RSS_LIMIT_BYTES,
    PressureDriver,
    SimulationEngine,
)

MEGABYTE = 1024 * 1024

PRESSURE_SCHEDULE = (
    (0.0, 120 * MEGABYTE),
    (15.0, 120 * MEGABYTE),
    (25.0, 440 * MEGABYTE),
    (35.0, 445 * MEGABYTE),
    (50.0, 445 * MEGABYTE),
    (51.0, 150 * MEGABYTE),
    (70.0, 150 * MEGABYTE),
)


class SLOSimulationTest(unittest.TestCase):
    def build_engine(self, seed: int = 20261211) -> SimulationEngine:
        return SimulationEngine(
            pressure_driver=PressureDriver(PRESSURE_SCHEDULE),
            cache_bytes=64 * MEGABYTE,
            rss_limit_bytes=RSS_LIMIT_BYTES,
            seed=seed,
        )

    def test_all_stated_slos_pass(self) -> None:
        results = evaluate(self.build_engine().run())
        for result in results:
            self.assertTrue(result.passed, msg=f"{result.name}: {result.observed}")
        self.assertTrue(all_passed(results))
        self.assertEqual(len(results), 5)

    def test_rss_never_breaches_limit_for_multiple_seeds(self) -> None:
        for seed in range(8):
            engine = self.build_engine(seed=seed)
            phases = engine.run()
            peak = max(phase.max_rss_bytes for phase in phases)
            self.assertLessEqual(peak, RSS_LIMIT_BYTES)

    def test_pressure_levels_are_engaged_and_released(self) -> None:
        engine = self.build_engine()
        engine.run()
        self.assertEqual(engine.peak_level, Level.CRITICAL)
        self.assertEqual(engine.monitor.level, Level.NORMAL)

    def test_critical_success_rate_floor(self) -> None:
        engine = self.build_engine()
        pressure = next(
            phase for phase in engine.run() if phase.name == "pressure"
        )
        self.assertGreaterEqual(
            pressure.success_rate(Priority.CRITICAL), 0.999
        )


if __name__ == "__main__":
    unittest.main()
