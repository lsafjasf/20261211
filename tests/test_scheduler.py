from __future__ import annotations

import tempfile
import threading
import time
import unittest
from pathlib import Path

from lease_scheduler import LeaseScheduler, TaskSpec


class SchedulerTestCase(unittest.TestCase):
    def setUp(self) -> None:
        self.tempdir = tempfile.TemporaryDirectory()
        self.db_path = Path(self.tempdir.name) / "leases.db"

    def tearDown(self) -> None:
        self.tempdir.cleanup()

    def test_submission_is_idempotent(self) -> None:
        scheduler = LeaseScheduler(self.db_path, cluster_id="cluster-a")
        start, end = 100.0, 200.0

        self.assertTrue(
            scheduler.submit("task-1", window_start=start, window_end=end, now=90.0)
        )
        self.assertFalse(
            scheduler.submit("task-1", window_start=start, window_end=end, now=90.0)
        )
        self.assertEqual(scheduler.ledger.stats().total, 1)

        different = TaskSpec("task-1", start, end, payload="v2")
        self.assertEqual(different.resolved_idempotency_key().__len__(), 64)
        self.assertNotEqual(
            TaskSpec("task-1", start, end).resolved_idempotency_key(),
            different.resolved_idempotency_key(),
        )

    def test_window_guards_and_miss_accounting(self) -> None:
        scheduler = LeaseScheduler(self.db_path, cluster_id="cluster-a")
        scheduler.submit(
            "early",
            window_start=100.0,
            window_end=110.0,
            idempotency_key="early-key",
            now=90.0,
        )
        scheduler.submit(
            "late",
            window_start=100.0,
            window_end=104.0,
            idempotency_key="late-key",
            now=90.0,
        )

        before = scheduler.dispatch_once(now=99.0)
        self.assertEqual(before.leases, ())

        expired = scheduler.dispatch_once(now=105.0)
        self.assertEqual(expired.missed, 1)
        self.assertEqual(len(expired.leases), 1)
        self.assertEqual(expired.leases[0].task_id, "early")

        stats = scheduler.ledger.stats()
        self.assertEqual(stats.dispatched, 1)
        self.assertEqual(stats.missed, 1)
        self.assertEqual(stats.missed_rate, 0.5)

    def test_two_clusters_never_claim_the_same_lease(self) -> None:
        setup = LeaseScheduler(self.db_path, cluster_id="setup")
        specs = [
            TaskSpec(
                task_id=f"task-{index}",
                window_start=100.0,
                window_end=200.0,
                idempotency_key=f"key-{index}",
            )
            for index in range(2000)
        ]
        self.assertEqual(setup.submit_many(specs, now=90.0), len(specs))

        delivered: list[str] = []
        delivered_lock = threading.Lock()

        def sink(lease: object) -> None:
            with delivered_lock:
                delivered.append(lease.idempotency_key)

        clusters = [
            LeaseScheduler(
                self.db_path,
                cluster_id=f"cluster-{index}",
                sink=sink,
                batch_size=127,
            )
            for index in range(2)
        ]

        def claim_all(scheduler: LeaseScheduler) -> None:
            while True:
                outcome = scheduler.dispatch_once(now=110.0)
                if not outcome.leases:
                    return

        threads = [
            threading.Thread(target=claim_all, args=(cluster,)) for cluster in clusters
        ]
        for thread in threads:
            thread.start()
        for thread in threads:
            thread.join(timeout=30)
            self.assertFalse(thread.is_alive())

        self.assertEqual(len(delivered), len(specs))
        self.assertEqual(len(set(delivered)), len(specs))
        stats = clusters[0].ledger.stats()
        self.assertEqual(stats.dispatched, len(specs))
        self.assertEqual(stats.duplicate_claims, 0)

    def test_backlog_lateness_stays_under_two_seconds(self) -> None:
        scheduler = LeaseScheduler(self.db_path, cluster_id="cluster-a")
        started = time.time()
        specs = [
            TaskSpec(
                task_id=f"task-{index}",
                window_start=started,
                window_end=started + 600.0,
                idempotency_key=f"key-{index}",
            )
            for index in range(1000)
        ]
        scheduler.submit_many(specs, now=started - 0.1)

        self.assertEqual(scheduler.drain(timeout_seconds=10.0), len(specs))
        stats = scheduler.ledger.stats()
        self.assertEqual(stats.dispatched, len(specs))
        self.assertLess(stats.max_lateness_seconds, 2.0)
        self.assertEqual(stats.missed_rate, 0.0)


if __name__ == "__main__":
    unittest.main()
