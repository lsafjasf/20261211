import time
import unittest

from distlock import (
    BackendFrozen,
    DistributedLockManager,
    IllegalPhaseTransition,
    InMemoryLockBackend,
    LockContended,
    LockTimeout,
    NamespacePhase,
)


def build_manager():
    old = InMemoryLockBackend("old")
    new = InMemoryLockBackend("new")
    return DistributedLockManager(old, new), old, new


class BasicSemanticsTest(unittest.TestCase):
    def test_legal_and_illegal_phase_transitions(self):
        manager, _, _ = build_manager()
        phases = manager.phases
        self.assertIs(phases.get("ns").phase, NamespacePhase.OLD)
        with self.assertRaises(IllegalPhaseTransition):
            phases.transition("ns", NamespacePhase.MIGRATING)
        phases.transition("ns", NamespacePhase.PREPARE)
        record = phases.transition("ns", NamespacePhase.MIGRATING)
        with self.assertRaises(IllegalPhaseTransition):
            phases.transition("ns", NamespacePhase.NEW, expected_version=record.version + 1)
        phases.transition("ns", NamespacePhase.NEW, expected_version=record.version)
        with self.assertRaises(IllegalPhaseTransition):
            phases.transition("ns", NamespacePhase.OLD)

    def test_contention_and_blocking_acquire(self):
        manager, _, _ = build_manager()
        first = manager.acquire("ns", "r", "w1", ttl=5)
        with self.assertRaises(LockContended):
            manager.try_acquire("ns", "r", "w2", ttl=5)

        def releaser():
            time.sleep(0.05)
            first.release()

        import threading
        threading.Thread(target=releaser).start()
        second = manager.acquire("ns", "r", "w2", ttl=5, timeout=2)
        self.assertEqual(second.owner, "w2")
        second.release()

    def test_acquire_timeout(self):
        manager, _, _ = build_manager()
        held = manager.acquire("ns", "r", "w1", ttl=5)
        with self.assertRaises(LockTimeout):
            manager.acquire("ns", "r", "w2", ttl=5, timeout=0.05)
        held.release()
        self.assertEqual(manager.metrics.timeouts, 1)

    def test_frozen_backend_cannot_grant(self):
        manager, old, _ = build_manager()
        old.freeze_namespace("ns")
        with self.assertRaises(BackendFrozen):
            old.try_acquire("ns", "r", "w1", 5, fencing_token=1)
        old.unfreeze_namespace("ns")
        lease = old.try_acquire("ns", "r", "w1", 5, fencing_token=2)
        old.release("ns", "r", lease.lease_id)

    def test_decommission_requires_drained_backend(self):
        manager, old, _ = build_manager()
        lease = manager.acquire("ns", "r", "w1", ttl=5)
        with self.assertRaises(RuntimeError):
            old.decommission_namespace("ns")
        lease.release()
        old.decommission_namespace("ns")
        with self.assertRaises(Exception):
            old.try_acquire("ns", "r2", "w1", 5, fencing_token=3)

    def test_fencing_tokens_are_monotonic(self):
        manager, _, _ = build_manager()
        tokens = []
        for i in range(5):
            lease = manager.acquire("ns", f"r{i}", "w", ttl=5)
            tokens.append(lease.fencing_token)
            lease.release()
        self.assertEqual(tokens, sorted(tokens))
        self.assertEqual(len(set(tokens)), 5)


if __name__ == "__main__":
    unittest.main()
