#!/usr/bin/env python3
"""Validate one account database-switchover report against all hard limits."""

from __future__ import annotations

import argparse
import json
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from account_migration.evaluate import evaluate_report
from account_migration.model import MigrationReport


def load_report(path: str) -> MigrationReport:
    with open(path, encoding="utf-8") as handle:
        data = json.load(handle)
    return MigrationReport(**data)


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("report", help="migration report JSON")
    parser.add_argument(
        "--json",
        action="store_true",
        help="emit the checks as JSON",
    )
    args = parser.parse_args()

    report = load_report(args.report)
    checks = evaluate_report(report)
    if args.json:
        print(json.dumps(
            [
                {"name": check.name, "passed": check.passed, "detail": check.detail}
                for check in checks
            ],
            ensure_ascii=False,
            indent=2,
        ))
    else:
        for check in checks:
            print(
                f"{'PASS' if check.passed else 'FAIL'} "
                f"{check.name}: {check.detail}"
            )
    passed = all(check.passed for check in checks)
    print("GATE:", "PASS" if passed else "FAIL")
    return 0 if passed else 1


if __name__ == "__main__":
    raise SystemExit(main())
