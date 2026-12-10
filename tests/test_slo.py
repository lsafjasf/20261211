import threading
import time
import unittest

from distlock import (
    DistributedLockManager,
    InMemoryLockBackend,
    MigrationCoordinator,
    NamespacePhase,
)

P99_BUDGET_SECONDS = 0.1


def build_manager():
    old = InMemoryLockBackend("old")
    new = InMemoryLockBackend("new")
    return DistributedLockManager(old, new, retry_interval=0.002), old, new


class LatencySloTest(unittest.TestCase):
    def _run_steady_state(self, manager, phase, workers=8, per_worker=250):
        namespace = f"ns-{phase.value}"
        if phase is NamespacePhase.NEW:
            coordinator = MigrationCoordinator(
                manager, prepare_seconds=0.01
            )
            coordinator.migrate(namespace)

        stop = threading.Event()
        barrier = threading.Barrier(workers + 1)

        def worker(worker_id):
            barrier.wait()
            for i in range(per_worker):
                resource = f"res-{i % 12}"
                lease = manager.acquire(
                    namespace, resource, f"w{worker_id}", ttl=5, timeout=10
                )
                lease.release()

        threads = [threading.Thread(target=worker, args=(i,)) for i in range(workers)]
        for thread in threads:
            thread.start()
        barrier.wait()
        for thread in threads:
            thread.join(timeout=30)
        return manager.metrics.acquire_wait

    def test_p99_acquire_wait_old_phase(self):
        manager, _, _ = build_manager()
        histogram = self._run_steady_state(manager, NamespacePhase.OLD)
        p99 = histogram.percentile(99)
        self.assertGreaterEqual(histogram.count, 1000)
        self.assertLess(
            p99, P99_BUDGET_SECONDS,
            msg=f"OLD phase p99={p99*1000:.2f}ms exceeds 100ms",
        )

    def test_p99_acquire_wait_new_phase(self):
        manager, _, _ = build_manager()
        histogram = self._run_steady_state(manager, NamespacePhase.NEW)
        p99 = histogram.percentile(99)
        self.assertGreaterEqual(histogram.count, 1000)
        self.assertLess(
            p99, P99_BUDGET_SECONDS,
            msg=f"NEW phase p99={p99*1000:.2f}ms exceeds 100ms",
        )

    def test_contended_wait_p99_under_budget(self):
        manager, _, _ = build_manager()
        namespace = "contended"
        stop = threading.Event()

        def holder_loop():
            while not stop.is_set():
                lease = manager.acquire(namespace, "hot", "holder", ttl=5)
                time.sleep(0.002)
                lease.release()
                time.sleep(0.002)

        holder = threading.Thread(target=holder_loop)
        holder.start()
        try:
            for _ in range(100):
                lease = manager.acquire(namespace, "hot", "waiter", ttl=5, timeout=10)
                lease.release()
        finally:
            stop.set()
            holder.join(timeout=5)

        p99 = manager.metrics.acquire_wait.percentile(99)
        self.assertLess(
            p99, P99_BUDGET_SECONDS,
            msg=f"contended p99={p99*1000:.2f}ms exceeds 100ms",
        )


if __name__ == "__main__":
    unittest.main()
