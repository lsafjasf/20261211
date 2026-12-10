"""Run the pressure simulation and print an SLO report."""

from __future__ import annotations

from load_shed.evaluate import all_passed, evaluate
from load_shed.levels import Priority
from load_shed.simulator import (
    RSS_LIMIT_BYTES,
    PressureDriver,
    SimulationEngine,
)

MEGABYTE = 1024 * 1024

# External (uncontrollable) RSS: idle baseline, ramp into pressure, plateau
# across the 30s pressure window, then release sharply at t=50s.
PRESSURE_SCHEDULE = (
    (0.0, 120 * MEGABYTE),
    (15.0, 120 * MEGABYTE),
    (25.0, 440 * MEGABYTE),
    (35.0, 445 * MEGABYTE),
    (50.0, 445 * MEGABYTE),
    (51.0, 150 * MEGABYTE),
    (70.0, 150 * MEGABYTE),
)


def main() -> int:
    driver = PressureDriver(PRESSURE_SCHEDULE)
    engine = SimulationEngine(
        pressure_driver=driver,
        cache_bytes=64 * MEGABYTE,
        rss_limit_bytes=RSS_LIMIT_BYTES,
    )
    phases = engine.run()

    print(f"{'phase':<14}{'duration':>9}{'crit succ':>11}{'hit rate':>10}"
          f"{'low rps':>9}{'max RSS':>10}")
    for phase in phases:
        print(
            f"{phase.name:<14}{phase.duration:>8.1f}s"
            f"{phase.success_rate(Priority.CRITICAL) * 100:>10.3f}%"
            f"{phase.hit_rate() * 100:>9.1f}%"
            f"{phase.throughput(Priority.LOW):>9.1f}"
            f"{phase.max_rss_bytes / MEGABYTE:>9.1f}M"
        )

    print("\nSLO results")
    results = evaluate(phases)
    for result in results:
        status = "PASS" if result.passed else "FAIL"
        print(f"[{status}] {result.name}: target {result.target}, observed {result.observed}")

    print(f"\npeak pressure level observed: {engine.peak_level.name}")
    return 0 if all_passed(results) else 1


if __name__ == "__main__":
    raise SystemExit(main())
