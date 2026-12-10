import shutil
import tempfile
import unittest
from pathlib import Path

from file_catalog_migration.model import ChangeEvent, FileMetadata
from file_catalog_migration.store import CatalogStore
from file_catalog_migration.workload import seed_row


def make_event(file_id: int, op_id: str, *, deleted: bool = False) -> ChangeEvent:
    meta = seed_row(file_id, base_ns=1_796_900_000_000_000_000)
    if deleted:
        return ChangeEvent.from_delete(
            FileMetadata.from_values(
                file_id=file_id,
                path=meta.canonical_path,
                size_bytes=meta.size_bytes,
                inode=meta.inode,
                checksum_sha256=meta.checksum_sha256,
                version=2,
                updated_at_ns=meta.updated_at_ns + 1,
                deleted=True,
            ),
            op_id,
            meta.updated_at_ns + 1,
        )
    return ChangeEvent.from_upsert(meta, op_id, meta.updated_at_ns)


class CatalogStoreTests(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix="fc0039-test-"))
        self.store = CatalogStore(self.tmp, "old")

    def tearDown(self):
        self.store.close()
        shutil.rmtree(self.tmp, ignore_errors=True)

    def test_crud_rename_and_tombstone(self):
        event = make_event(1, "op-1")
        self.assertTrue(self.store.apply_event(event))
        meta = self.store.get_by_path(event.payload["path"])
        self.assertIsNotNone(meta)
        self.assertEqual(meta.version, 1)

        renamed = FileMetadata.from_values(
            file_id=1,
            path="/data/renamed/file-0000000001.dat",
            size_bytes=meta.size_bytes,
            inode=meta.inode,
            checksum_sha256=meta.checksum_sha256,
            version=2,
            updated_at_ns=meta.updated_at_ns + 10,
        )
        self.store.apply_event(
            ChangeEvent.from_upsert(renamed, "op-2", renamed.updated_at_ns)
        )
        self.assertIsNone(self.store.get_by_path(event.payload["path"]))
        moved = self.store.get_by_path(renamed.canonical_path)
        self.assertEqual(moved.file_id, 1)
        self.assertEqual(moved.version, 2)

        self.store.apply_event(make_event(1, "op-3", deleted=True))
        self.assertIsNone(self.store.get_by_path(renamed.canonical_path))
        hidden = self.store.get_by_id(1, include_deleted=True)
        self.assertTrue(hidden.deleted)

    def test_journal_op_id_is_idempotent(self):
        event = make_event(2, "dup-op")
        self.assertTrue(self.store.apply_event(event))
        self.assertFalse(self.store.apply_event(event))
        self.assertEqual(self.store.journal_size(), 1)
        self.assertEqual(self.store.active_count(), 1)

    def test_apply_journal_event_is_idempotent(self):
        events = [make_event(file_id, f"batch-{file_id}") for file_id in range(10, 20)]
        applied = self.store.apply_events_batch(events)
        self.assertEqual(applied, 10)
        self.assertEqual(self.store.apply_events_batch(events), 0)
        self.assertEqual(self.store.active_count(), 10)

    def test_bulk_seed_clone_and_verification(self):
        rows = [seed_row(file_id, base_ns=1_796_900_000_000_000_000)
                for file_id in range(100, 300)]
        self.assertEqual(self.store.bulk_seed(rows), 200)
        snapshot = self.tmp / "tmp" / "snapshot.db"
        self.store.hot_copy_to(snapshot)

        target = CatalogStore(self.tmp, "new")
        target.close()
        shutil.move(snapshot, target.db_path)
        reopened = CatalogStore(self.tmp, "new")
        self.assertEqual(reopened.active_count(), 200)
        result = reopened.verify_projections()
        self.assertEqual(result["path_projection_errors"], 0)
        old_paths, old_ids = self.store.snapshot_paths()
        new_paths, new_ids = reopened.snapshot_paths()
        self.assertEqual(old_paths, new_paths)
        self.assertEqual(old_ids, new_ids)
        reopened.close()


if __name__ == "__main__":
    unittest.main()
