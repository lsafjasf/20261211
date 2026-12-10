import unittest

from account_migration.evaluate import all_passed, evaluate_report
from account_migration.model import MigrationReport


def report(**overrides) -> MigrationReport:
    values = {
        "account_id": "acct-a",
        "completed": True,
        "write_attempts": 20_000,
        "write_failures": 0,
        "cross_account_reads": 0,
        "duration_seconds": 12.0,
        "max_write_delay_seconds": 2.0,
        "account_data_bytes": 1_000_000,
        "extra_storage_bytes": 200_000,
        "max_concurrent_migrations": 1,
    }
    values.update(overrides)
    return MigrationReport(**values)


class EvaluateReportTest(unittest.TestCase):
    def test_healthy_report_passes(self) -> None:
        self.assertTrue(all_passed(report()))

    def test_failure_rate_is_strictly_below_one_basis_point(self) -> None:
        self.assertFalse(all_passed(report(write_attempts=10_000, write_failures=1)))
        self.assertTrue(all_passed(report(write_attempts=10_001, write_failures=1)))

    def test_every_hard_limit_is_inclusive_except_failure_rate(self) -> None:
        self.assertTrue(all_passed(report(duration_seconds=20.0)))
        self.assertFalse(all_passed(report(duration_seconds=20.001)))
        self.assertTrue(all_passed(report(max_write_delay_seconds=5.0)))
        self.assertFalse(all_passed(report(max_write_delay_seconds=5.001)))
        self.assertTrue(all_passed(report(extra_storage_bytes=250_000)))
        self.assertFalse(all_passed(report(extra_storage_bytes=250_001)))

    def test_any_leak_or_second_migration_fails(self) -> None:
        self.assertFalse(all_passed(report(cross_account_reads=1)))
        self.assertFalse(all_passed(report(max_concurrent_migrations=2)))
        self.assertFalse(all_passed(report(completed=False)))

    def test_details_are_returned_for_every_check(self) -> None:
        checks = evaluate_report(report())
        self.assertEqual(
            {check.name for check in checks},
            {
                "completed",
                "write_failure_rate",
                "cross_account_reads",
                "duration",
                "write_delay",
                "extra_storage",
                "concurrent_migrations",
            },
        )


if __name__ == "__main__":
    unittest.main()
