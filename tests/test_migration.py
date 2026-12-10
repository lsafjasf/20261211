import threading
import time
import unittest

from distlock import (
    CutoverTimeout,
    DistributedLockManager,
    InMemoryLockBackend,
    MigrationCoordinator,
    NamespacePhase,
)


def build(prepare_ttl_cap=1.0):
    old = InMemoryLockBackend("old")
    new = InMemoryLockBackend("new")
    manager = DistributedLockManager(
        old, new, prepare_ttl_cap=prepare_ttl_cap
    )
    coordinator = MigrationCoordinator(
        manager,
        cutover_budget=5.0,
        prepare_seconds=0.05,
        retention_seconds=600.0,
    )
    return manager, coordinator, old, new


class CutoverTest(unittest.TestCase):
    def test_flip_routes_all_new_grants_to_new_backend(self):
        manager, coordinator, old, new = build()
        before = manager.acquire("ns", "r1", "w", ttl=2)
        self.assertEqual(before.backend_name, "old")
        before.release()

        result = coordinator.migrate("ns")
        self.assertIs(manager.phases.get("ns").phase, NamespacePhase.NEW)
        self.assertLessEqual(result.cutover_seconds, 5.0)
        self.assertEqual(old.outstanding("ns"), 0)
        self.assertEqual(new.outstanding("ns"), 0)

        after = manager.acquire("ns", "r1", "w", ttl=2)
        self.assertEqual(after.backend_name, "new")
        after.release()

    def test_cutover_under_five_seconds_with_active_workload(self):
        manager, coordinator, old, new = build(prepare_ttl_cap=0.2)
        stop = threading.Event()

        def worker():
            while not stop.is_set():
                lease = manager.acquire("ns", "hot", "worker", ttl=0.1, timeout=10)
                time.sleep(0.01)
                lease.release()

        threads = [threading.Thread(target=worker) for _ in range(4)]
        for thread in threads:
            thread.start()
        time.sleep(0.1)

        started = time.monotonic()
        result = coordinator.migrate("ns")
        elapsed = time.monotonic() - started
        stop.set()
        for thread in threads:
            thread.join(timeout=2)

        self.assertLessEqual(elapsed, 5.0)
        self.assertLessEqual(result.cutover_seconds, 5.0)
        self.assertIs(manager.phases.get("ns").phase, NamespacePhase.NEW)
        self.assertEqual(old.outstanding("ns"), 0)

    def test_blocked_acquirer_wakes_on_flip_and_lands_on_new_backend(self):
        manager, coordinator, _, _ = build()
        manager.phases.transition("ns", NamespacePhase.PREPARE)
        manager.phases.transition("ns", NamespacePhase.MIGRATING)
        manager.old_backend.freeze_namespace("ns")
        outcomes = {}

        def waiter():
            started = time.monotonic()
            lease = manager.acquire("ns", "r", "waiter", ttl=2, timeout=10)
            outcomes["backend"] = lease.backend_name
            outcomes["waited"] = time.monotonic() - started
            lease.release()

        thread = threading.Thread(target=waiter)
        thread.start()
        time.sleep(0.05)
        self.assertNotIn("backend", outcomes)
        coordinator.migrate("ns")
        thread.join(timeout=5)

        self.assertEqual(outcomes.get("backend"), "new")
        self.assertLessEqual(outcomes.get("waited", 10), 5.0)

    def test_drain_timeout_rolls_back_and_preserves_service(self):
        manager, coordinator, old, _ = build()
        stuck = manager.acquire("ns", "r", "stuck", ttl=30)
        coordinator.cutover_budget = 0.1
        with self.assertRaises(CutoverTimeout):
            coordinator.migrate("ns")
        self.assertIs(manager.phases.get("ns").phase, NamespacePhase.PREPARE)

        lease = manager.acquire("ns", "r2", "w", ttl=2)
        self.assertEqual(lease.backend_name, "old")
        lease.release()
        stuck.release()

        coordinator.cutover_budget = 5.0
        result = coordinator.migrate("ns")
        self.assertIs(manager.phases.get("ns").phase, NamespacePhase.NEW)
        self.assertLessEqual(result.cutover_seconds, 5.0)


if __name__ == "__main__":
    unittest.main()
