import unittest

from account_migration.coordinator import (
    DeadlineExceeded,
    MigrationCoordinator,
    StorageBudgetExceeded,
    WriteDelayExceeded,
)
from account_migration.evaluate import all_passed
from account_migration.routing import MigrationBusy, MigrationSlot, RouteTable
from account_migration.store import AccountStore, CrossAccountAccessError


class FakeClock:
    def __init__(self) -> None:
        self.now = 0.0

    def __call__(self) -> float:
        return self.now

    def advance(self, seconds: float) -> None:
        self.now += seconds


def build(name: str = "acct-a") -> tuple[
    MigrationCoordinator, RouteTable, AccountStore, AccountStore, FakeClock
]:
    source = AccountStore("source-db")
    other = AccountStore("other-db")
    target = AccountStore("target-db")
    for index in range(10):
        source.put(name, f"base-{index}", b"x" * 100)
    other.put("acct-b", "b-only", b"b" * 100)

    routes = RouteTable()
    routes.register(name, source)
    routes.register("acct-b", other)
    clock = FakeClock()
    coordinator = MigrationCoordinator(routes, clock=clock)
    return coordinator, routes, source, target, clock


class MigrationCoordinatorTest(unittest.TestCase):
    def test_switchover_meets_all_hard_limits(self) -> None:
        coordinator, routes, source, target, clock = build()

        def workload(phase: str, current: MigrationCoordinator) -> None:
            if phase == "streaming":
                clock.advance(4)
                current.write("acct-a", "stream-1", b"s" * 40)
                current.write("acct-a", "stream-2", b"s" * 40)
                current.write("acct-b", "other-write", b"o" * 20)
            elif phase == "frozen":
                current.write("acct-a", "frozen-1", b"f" * 30)
                self.assertEqual(current.read("acct-a", "acct-a", "frozen-1"), b"f" * 30)
                clock.advance(3)
                current.write("acct-a", "frozen-2", b"f" * 30)

        report = coordinator.run("acct-a", target, workload)
        self.assertTrue(all_passed(report))
        self.assertEqual(report.duration_seconds, 7.0)
        self.assertEqual(report.max_write_delay_seconds, 3.0)
        self.assertEqual(report.write_attempts, 4)
        self.assertEqual(report.write_failures, 0)

        self.assertIs(routes.resolve("acct-a").store, target)
        self.assertEqual(target.account_ids(), {"acct-a"})
        self.assertEqual(target.get("acct-a", "acct-a", "frozen-1"), b"f" * 30)
        other_value = routes.resolve("acct-b").store.get(
            "acct-b", "acct-b", "b-only"
        )
        self.assertEqual(other_value, b"b" * 100)
        self.assertIsNotNone(source.get("acct-a", "acct-a", "base-0"))

    def test_cross_account_read_is_denied(self) -> None:
        coordinator, _, _, _, _ = build()
        with self.assertRaises(CrossAccountAccessError):
            coordinator.read("acct-a", "acct-b", "b-only")

    def test_second_account_cannot_start_inside_first(self) -> None:
        coordinator, routes, _, _, _ = build()
        second_target = AccountStore("second-target")

        def workload(phase: str, current: MigrationCoordinator) -> None:
            if phase == "streaming":
                with self.assertRaises(MigrationBusy):
                    current.run("acct-b", second_target)

        report = coordinator.run("acct-a", AccountStore("target-db"), workload)
        self.assertTrue(report.completed)
        self.assertEqual(routes.resolve("acct-b").store.name, "other-db")

    def test_deadline_aborts_before_route_flip(self) -> None:
        coordinator, routes, source, target, clock = build()

        def workload(phase: str, current: MigrationCoordinator) -> None:
            if phase == "streaming":
                clock.advance(21)

        with self.assertRaises(DeadlineExceeded):
            coordinator.run("acct-a", target, workload)
        self.assertEqual(routes.resolve("acct-a").store.name, "source-db")
        self.assertIsNone(coordinator.slot.active_account)

    def test_frozen_writes_are_replayed_to_source_on_abort(self) -> None:
        coordinator, routes, source, target, clock = build()

        def workload(phase: str, current: MigrationCoordinator) -> None:
            if phase == "frozen":
                current.write("acct-a", "late", b"l" * 20)
                clock.advance(6)

        with self.assertRaises(WriteDelayExceeded):
            coordinator.run("acct-a", target, workload)
        self.assertEqual(routes.resolve("acct-a").store.name, "source-db")
        self.assertEqual(source.get("acct-a", "acct-a", "late"), b"l" * 20)
        self.assertIsNone(coordinator.slot.active_account)

    def test_storage_budget_aborts_without_losing_source_writes(self) -> None:
        coordinator, routes, source, target, clock = build()

        def workload(phase: str, current: MigrationCoordinator) -> None:
            if phase == "streaming":
                current.write("acct-a", "big-1", b"g" * 120)
                current.write("acct-a", "big-2", b"g" * 120)

        with self.assertRaises(StorageBudgetExceeded):
            coordinator.run("acct-a", target, workload)
        self.assertEqual(routes.resolve("acct-a").store.name, "source-db")
        self.assertEqual(source.get("acct-a", "acct-a", "big-1"), b"g" * 120)
        self.assertEqual(source.get("acct-a", "acct-a", "big-2"), b"g" * 120)
        self.assertIsNone(coordinator.slot.active_account)

    def test_slot_can_be_acquired_directly_to_block_a_migration(self) -> None:
        coordinator, _, _, _, _ = build()
        slot = MigrationSlot()
        token = slot.acquire("acct-a")
        blocked = MigrationCoordinator(coordinator.routes, slot=slot)
        with self.assertRaises(MigrationBusy):
            blocked.run("acct-b", AccountStore("blocked-target"))
        slot.release(token)


if __name__ == "__main__":
    unittest.main()
