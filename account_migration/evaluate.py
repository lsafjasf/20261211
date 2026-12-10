"""Strict PASS/FAIL evaluation for an account switchover report."""

from __future__ import annotations

from .model import Limits, MigrationReport, SloCheck


def evaluate_report(
    report: MigrationReport, limits: Limits | None = None
) -> list[SloCheck]:
    limits = limits or Limits()
    checks = [
        SloCheck(
            "completed",
            report.completed,
            "completed" if report.completed else "migration did not complete",
        ),
        SloCheck(
            "write_failure_rate",
            report.write_failure_rate < limits.max_write_failure_rate,
            f"{report.write_failure_rate:.6%} "
            f"(max <{limits.max_write_failure_rate:.2%})",
        ),
        SloCheck(
            "cross_account_reads",
            report.cross_account_reads <= limits.max_cross_account_reads,
            f"{report.cross_account_reads} "
            f"(max {limits.max_cross_account_reads})",
        ),
        SloCheck(
            "duration",
            report.duration_seconds <= limits.max_duration_seconds,
            f"{report.duration_seconds:.3f}s "
            f"(max {limits.max_duration_seconds:.0f}s)",
        ),
        SloCheck(
            "write_delay",
            report.max_write_delay_seconds <= limits.max_write_delay_seconds,
            f"{report.max_write_delay_seconds:.3f}s "
            f"(max {limits.max_write_delay_seconds:.0f}s)",
        ),
        SloCheck(
            "extra_storage",
            report.extra_storage_ratio <= limits.max_extra_storage_ratio,
            f"{report.extra_storage_ratio:.2%} "
            f"(max {limits.max_extra_storage_ratio:.0%})",
        ),
        SloCheck(
            "concurrent_migrations",
            report.max_concurrent_migrations <= limits.max_concurrent_migrations,
            f"{report.max_concurrent_migrations} "
            f"(max {limits.max_concurrent_migrations})",
        ),
    ]
    return checks


def all_passed(report: MigrationReport, limits: Limits | None = None) -> bool:
    return all(check.passed for check in evaluate_report(report, limits))
