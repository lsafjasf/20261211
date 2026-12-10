import shutil
import tempfile
import unittest
from pathlib import Path

from file_catalog_migration.coordinator import (
    CutoverBlocked,
    MigrationCoordinator,
)
from file_catalog_migration.dualwrite import DualWriter
from file_catalog_migration.model import ChangeEvent
from file_catalog_migration.store import CatalogStore
from file_catalog_migration.workload import migration_traffic, seed_rows


class CoordinatorMigrationTests(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix="fc0039-coord-"))
        self.old = CatalogStore(self.tmp, "old")
        for batch in seed_rows(2000, batch_size=1000):
            self.old.bulk_seed(batch)
        self.new = CatalogStore(self.tmp, "new")
        self.dual = DualWriter(self.old, self.new)
        self.coordinator = MigrationCoordinator(self.tmp, self.dual)

    def tearDown(self):
        self.dual.old.close()
        self.dual.new.close()
        shutil.rmtree(self.tmp, ignore_errors=True)

    def _apply_traffic(self):
        ids = list(range(1, 2001))
        events, _ = migration_traffic(existing_ids=ids, id_start=9_000_000)
        for order, event in enumerate(events):
            self.dual.write(
                ChangeEvent(
                    op_id=event.op_id,
                    op_type=event.op_type,
                    file_id=event.file_id,
                    payload=event.payload,
                    created_at_ns=event.created_at_ns,
                    source_seq=order + 1,
                )
            )
        self.dual.flush()

    def test_end_to_end_dual_write_cutover_and_rollback(self):
        self.coordinator.bootstrap_new_catalog()
        self._apply_traffic()
        verification = self.coordinator.preflight()
        self.assertTrue(verification.ok)

        switch_seconds = self.coordinator.switch_to_new()
        self.assertLessEqual(switch_seconds, 12.0)
        self.assertEqual(self.dual.route.active_side, "new")
        self.assertEqual(self.coordinator.phase, "NEW_PRIMARY")
        self.assertEqual(self.dual.old.active_count(), self.dual.new.active_count())

        self.coordinator.rollback_to_old()
        self.assertEqual(self.dual.route.active_side, "old")
        self.assertEqual(self.coordinator.phase, "OLD_PRIMARY")

    def test_corrupt_new_path_blocks_cutover_and_keeps_old_primary(self):
        self.coordinator.bootstrap_new_catalog()
        self._apply_traffic()
        self.coordinator.inject_corrupt_new_path(42)

        with self.assertRaises(CutoverBlocked):
            self.coordinator.preflight()
        self.assertEqual(self.dual.route.active_side, "old")
        self.assertEqual(self.coordinator.phase, "SWITCH_BLOCKED")

    def test_failed_target_apply_is_repaired_by_journal_replay(self):
        self.coordinator.bootstrap_new_catalog()
        self._apply_traffic()

        # Simulate a target that only received part of the stream.
        target = self.dual.new
        target.conn.execute("DELETE FROM change_journal")
        partial = self.dual.old.journal_events_after_seq(0, limit=50)
        target.apply_events_batch(partial[:25])
        self.assertLess(target.journal_size(), self.dual.old.journal_size())

        replayed = self.coordinator.catch_up()
        self.assertGreater(replayed, 0)
        self.assertEqual(target.journal_size(), self.dual.old.journal_size())
        verification = self.coordinator.verify_full()
        self.assertTrue(verification.ok)


if __name__ == "__main__":
    unittest.main()
