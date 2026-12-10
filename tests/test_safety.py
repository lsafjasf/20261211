import threading
import time
import unittest

from distlock import (
    BackendDecommissioned,
    BackendFrozen,
    DistributedLockManager,
    FakeClock,
    InMemoryLockBackend,
    MigrationCoordinator,
    NamespacePhase,
    SafetyAuditor,
)


class MutualExclusionStressTest(unittest.TestCase):
    def test_zero_dual_hold_and_zero_lost_lock_across_cutover(self):
        old = InMemoryLockBackend("old")
        new = InMemoryLockBackend("new")
        manager = DistributedLockManager(
            old, new, prepare_ttl_cap=0.3, retry_interval=0.002
        )
        coordinator = MigrationCoordinator(
            manager,
            cutover_budget=5.0,
            prepare_seconds=0.1,
            retention_seconds=600.0,
        )

        namespace = "orders"
        resources = [(namespace, f"res-{i}") for i in range(6)]
        stop = threading.Event()
        violations = []

        auditor = SafetyAuditor(manager, resources, interval=0.0005)

        def worker(worker_id):
            while not stop.is_set():
                for ns, resource in resources:
                    if stop.is_set():
                        return
                    lease = manager.acquire(
                        ns, resource, f"w{worker_id}", ttl=0.5, timeout=10
                    )
                    holder = manager.current_holder(ns, resource)
                    if holder is None or holder[1].lease_id != lease.lease_id:
                        violations.append(
                            f"lost lock {ns}/{resource} for w{worker_id}"
                        )
                    time.sleep(0.002)
                    lease.release()

        threads = [threading.Thread(target=worker, args=(i,)) for i in range(8)]
        auditor.start()
        for thread in threads:
            thread.start()
        time.sleep(0.2)

        result = coordinator.migrate(namespace)
        grants_at_flip = dict(manager.metrics.grants_by_backend)
        flip_at = time.monotonic()
        time.sleep(0.3)
        grants_after = dict(manager.metrics.grants_by_backend)

        stop.set()
        for thread in threads:
            thread.join(timeout=5)
        report = auditor.stop()

        self.assertEqual(violations, [])
        self.assertTrue(report.safe, msg=f"dual-hold: {report.dual_hold_events}")
        self.assertLessEqual(result.cutover_seconds, 5.0)
        self.assertEqual(old.outstanding(namespace), 0)
        self.assertEqual(
            grants_after.get("old", 0), grants_at_flip.get("old", 0),
            "legacy backend must not grant any lock after the freeze/flip",
        )
        self.assertGreater(grants_after.get("new", 0), 0)
        self.assertLess(time.monotonic() - flip_at, 5.0)

    def test_migration_is_scoped_per_namespace(self):
        old = InMemoryLockBackend("old")
        new = InMemoryLockBackend("new")
        manager = DistributedLockManager(old, new, prepare_ttl_cap=0.3)
        coordinator = MigrationCoordinator(
            manager, cutover_budget=5.0, prepare_seconds=0.02
        )

        coordinator.migrate("orders")
        self.assertIs(manager.phases.get("orders").phase, NamespacePhase.NEW)
        self.assertIs(manager.phases.get("billing").phase, NamespacePhase.OLD)

        migrated = manager.acquire("orders", "r", "w", ttl=2)
        untouched = manager.acquire("billing", "r", "w", ttl=2)
        self.assertEqual(migrated.backend_name, "new")
        self.assertEqual(untouched.backend_name, "old")
        migrated.release()
        untouched.release()


class RetentionTest(unittest.TestCase):
    def _build_with_fake_clock(self):
        clock = FakeClock()
        old = InMemoryLockBackend("old", clock=clock)
        new = InMemoryLockBackend("new", clock=clock)
        manager = DistributedLockManager(old, new, clock=clock)
        coordinator = MigrationCoordinator(
            manager,
            cutover_budget=5.0,
            prepare_seconds=0.0,
            retention_seconds=600.0,
            clock=clock,
        )
        return clock, old, new, manager, coordinator

    def test_legacy_backend_frozen_during_retention_then_decommissioned(self):
        clock, old, new, manager, coordinator = self._build_with_fake_clock()
        lease = manager.acquire("ns", "r", "w", ttl=2)
        lease.release()
        result = coordinator.migrate("ns")
        self.assertAlmostEqual(
            result.retention_until - result.drained_at, 600.0
        )

        with self.assertRaises(BackendFrozen):
            old.try_acquire("ns", "r2", "w", 5, fencing_token=99)
        new_lease = manager.acquire("ns", "r", "w", ttl=2)
        self.assertEqual(new_lease.backend_name, "new")
        new_lease.release()

        clock.advance(599.0)
        self.assertEqual(coordinator.reap_expired(), [])
        with self.assertRaises(BackendFrozen):
            old.try_acquire("ns", "r2", "w", 5, fencing_token=99)

        clock.advance(2.0)
        self.assertEqual(coordinator.reap_expired(), ["ns"])
        with self.assertRaises(BackendDecommissioned):
            old.try_acquire("ns", "r2", "w", 5, fencing_token=99)

        still_new = manager.acquire("ns", "r", "w", ttl=2)
        self.assertEqual(still_new.backend_name, "new")
        still_new.release()

    def test_background_reaper_decommissions_after_retention(self):
        old = InMemoryLockBackend("old")
        new = InMemoryLockBackend("new")
        manager = DistributedLockManager(old, new)
        coordinator = MigrationCoordinator(
            manager,
            cutover_budget=5.0,
            prepare_seconds=0.01,
            retention_seconds=0.2,
        )
        lease = manager.acquire("ns", "r", "w", ttl=2)
        lease.release()
        coordinator.migrate("ns")
        coordinator.start_reaper(interval=0.05)
        deadline = time.monotonic() + 3.0
        while time.monotonic() < deadline:
            try:
                old.try_acquire("ns", "probe", "w", 5, fencing_token=99)
            except BackendFrozen:
                time.sleep(0.05)
            except BackendDecommissioned:
                break
        coordinator.stop_reaper()
        with self.assertRaises(BackendDecommissioned):
            old.try_acquire("ns", "r2", "w", 5, fencing_token=99)


if __name__ == "__main__":
    unittest.main()
