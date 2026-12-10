"""Run the reference switchover and print its evidence report."""

from __future__ import annotations

import argparse
import json
from pathlib import Path

from account_migration.coordinator import MigrationCoordinator
from account_migration.evaluate import evaluate_report
from account_migration.routing import RouteTable
from account_migration.store import AccountStore


class Clock:
    def __init__(self) -> None:
        self.now = 0.0

    def __call__(self) -> float:
        return self.now

    def advance(self, seconds: float) -> None:
        self.now += seconds


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--report-path",
        help="also write the JSON evidence report to this path",
    )
    args = parser.parse_args()

    source = AccountStore("source-db")
    target = AccountStore("target-db")
    other = AccountStore("other-db")
    for index in range(2_000):
        source.put("acct-a", f"row-{index:04d}", b"x" * 5_000)
    other.put("acct-b", "private", b"b" * 5_000)

    routes = RouteTable()
    routes.register("acct-a", source)
    routes.register("acct-b", other)
    clock = Clock()
    coordinator = MigrationCoordinator(routes, clock=clock)

    def workload(phase: str, current: MigrationCoordinator) -> None:
        if phase == "streaming":
            clock.advance(9)
            for index in range(50):
                current.write("acct-a", f"stream-{index:02d}", b"s" * 5_000)
        elif phase == "frozen":
            current.write("acct-a", "frozen-00", b"f" * 5_000)
            clock.advance(4)
            for index in range(1, 30):
                current.write("acct-a", f"frozen-{index:02d}", b"f" * 5_000)

    report = coordinator.run("acct-a", target, workload)
    if args.report_path:
        Path(args.report_path).write_text(
            json.dumps(report.__dict__, ensure_ascii=False, indent=2) + "\n",
            encoding="utf-8",
        )
    print(json.dumps(report.__dict__, ensure_ascii=False, indent=2))
    for check in evaluate_report(report):
        print(f"{'PASS' if check.passed else 'FAIL'} {check.name}: {check.detail}")
    print("GATE:", "PASS" if all(c.passed for c in evaluate_report(report)) else "FAIL")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
