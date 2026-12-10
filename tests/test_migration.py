"""迁移正确性测试：零遗漏、元数据保真、断点续传、限速约束、对账误差率。"""

import os
import shutil
import tempfile
import threading
import time
import unittest

from dlq_migration.migrator import SnapshotMigrator
from dlq_migration.ratelimit import ConsumerThrottle, TokenBucket
from dlq_migration.store import DeadLetterStore, new_record
from dlq_migration.tracker import DeltaSync
from dlq_migration.verify import verify


def make_records(prefix, n, base=0):
    return [
        new_record(
            record_id=f"{prefix}-{base + i:08d}",
            payload=f"payload-{base + i}".encode(),
            retention_deadline=1_700_000_000 + i,
            redelivery_count=(base + i) % 17,
            source_labels={"topic": "orders", "idx": str(base + i)},
        )
        for i in range(n)
    ]


class MigrationTestCase(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix="dlq-test-")
        self.source = DeadLetterStore(os.path.join(self.tmp, "src.db"))
        self.target = DeadLetterStore(os.path.join(self.tmp, "tgt.db"))

    def tearDown(self):
        self.source.close()
        self.target.close()
        shutil.rmtree(self.tmp, ignore_errors=True)

    def test_snapshot_preserves_metadata(self):
        recs = make_records("a", 500)
        self.source.upsert_many(recs, track=False)
        SnapshotMigrator(self.source, self.target, chunk_size=64).run()
        result = verify(self.source, self.target)
        self.assertTrue(result.passed, result.summary())
        self.assertEqual(self.target.count(), 500)
        got = {r.record_id: r for r in self.target.get_many([r.record_id for r in recs[:10]])}
        for r in recs[:10]:
            g = got[r.record_id]
            self.assertEqual(g.retention_deadline, r.retention_deadline)
            self.assertEqual(g.redelivery_count, r.redelivery_count)
            self.assertEqual(g.source_labels, r.source_labels)

    def test_new_dead_letters_during_migration_tracked(self):
        """迁移进行中写入的新死信必须被 outbox 立即追踪并最终到达目标端。"""
        self.source.upsert_many(make_records("old", 2000), track=False)
        migrator = SnapshotMigrator(self.source, self.target, chunk_size=100)

        stop = threading.Event()

        def writer():
            store = DeadLetterStore(os.path.join(self.tmp, "src.db"))
            n = 0
            while not stop.is_set() and n < 200:
                store.upsert_many(make_records("new", 5, base=n * 5), track=True)
                n += 1
                time.sleep(0.005)
            store.close()

        t = threading.Thread(target=writer)
        t.start()
        migrator.copy_snapshot()
        stop.set()
        t.join()
        DeltaSync(self.source, self.target).sync_until_caught_up(max_lag=0, idle_rounds=2)

        result = verify(self.source, self.target)
        self.assertTrue(result.passed, result.summary())
        self.assertEqual(self.source.count(), self.target.count())
        self.assertGreater(self.source.max_outbox_seq(), 0)

    def test_deletes_propagate(self):
        recs = make_records("d", 100)
        self.source.upsert_many(recs, track=True)
        SnapshotMigrator(self.source, self.target).run()
        self.source.delete_many([r.record_id for r in recs[:30]], track=True)
        DeltaSync(self.source, self.target).sync_until_caught_up(max_lag=0, idle_rounds=2)
        result = verify(self.source, self.target)
        self.assertTrue(result.passed, result.summary())
        self.assertEqual(self.target.count(), 70)

    def test_checkpoint_resume(self):
        """快照中断后从检查点续传，不重复、不遗漏。"""
        recs = make_records("r", 1000)
        self.source.upsert_many(recs, track=False)

        migrator = SnapshotMigrator(self.source, self.target, chunk_size=100)
        # 模拟中断：手动拷一块后写检查点，再开新实例续传
        chunk = self.source.scan_chunk("", 100)
        self.target.upsert_many(chunk, track=False)
        self.target.save_checkpoint(
            "snapshot.state",
            '{"seq0": 0, "last_id": "%s", "done": false}' % chunk[-1].record_id,
        )
        migrator.copy_snapshot()
        result = verify(self.source, self.target)
        self.assertTrue(result.passed, result.summary())
        self.assertEqual(self.target.count(), 1000)

    def test_rerun_idempotent(self):
        self.source.upsert_many(make_records("i", 300), track=False)
        SnapshotMigrator(self.source, self.target).run()
        SnapshotMigrator(self.source, self.target).run()  # 再跑一遍
        result = verify(self.source, self.target)
        self.assertTrue(result.passed, result.summary())
        self.assertEqual(self.target.count(), 300)

    def test_verify_detects_redelivery_tamper(self):
        recs = make_records("t", 200)
        self.source.upsert_many(recs, track=False)
        SnapshotMigrator(self.source, self.target).run()
        # 篡改目标端 1 条记录的重投计数：200 条中 1 条 = 0.5% > 0.01%，必须不通过
        bad = recs[0]
        tampered = new_record(bad.record_id, bad.payload, bad.retention_deadline,
                              bad.redelivery_count + 1, bad.source_labels)
        self.target.upsert_many([tampered], track=False)
        result = verify(self.source, self.target)
        self.assertFalse(result.passed)
        self.assertAlmostEqual(result.redelivery_error_rate, 1 / 200, places=6)
        self.assertEqual(len(result.missing_ids), 0)

    def test_verify_detects_missing(self):
        recs = make_records("m", 50)
        self.source.upsert_many(recs, track=False)
        self.target.upsert_many(recs[:49], track=False)
        result = verify(self.source, self.target)
        self.assertFalse(result.passed)
        self.assertEqual(len(result.missing_ids), 1)


class ThrottleTestCase(unittest.TestCase):
    def test_consumer_factor_clamped_to_50_percent(self):
        throttle = ConsumerThrottle(baseline_rate=10000)
        self.assertEqual(throttle.set_factor(0.2), 0.5)   # 请求 20% 被钳到 50%
        self.assertEqual(throttle.effective_rate, 5000)
        self.assertEqual(throttle.set_factor(0.8), 0.8)
        self.assertEqual(throttle.set_factor(1.5), 1.0)

    def test_token_bucket_limits_rate(self):
        bucket = TokenBucket(rate=2000, burst=100)
        started = time.monotonic()
        bucket.acquire(500)
        elapsed = time.monotonic() - started
        # 500 个令牌、初始 100、速率 2000/s：至少等 (500-100)/2000 = 0.2s
        self.assertGreaterEqual(elapsed, 0.15)
        self.assertLess(elapsed, 1.0)


if __name__ == "__main__":
    unittest.main()
