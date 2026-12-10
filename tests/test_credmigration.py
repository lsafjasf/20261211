import time
import unittest

from credmigration.hashes import (
    hash_legacy,
    hash_password,
    needs_upgrade,
    verify_password,
)
from credmigration.manager import (
    CredentialMigrationManager,
    MigrationError,
    MigrationState,
)
from credmigration.stores import CredentialRecord, CredentialStore


def build_manager(grace_seconds=7_200.0, iterations=1_000):
    legacy = CredentialStore("legacy")
    new = CredentialStore("new")
    manager = CredentialMigrationManager(
        legacy,
        new,
        grace_seconds=grace_seconds,
        pbkdf2_iterations=iterations,
        clock=time.monotonic,
    )
    return legacy, new, manager


class HashTests(unittest.TestCase):
    def test_legacy_round_trip(self):
        encoded = hash_legacy("hunter2")
        self.assertTrue(encoded.startswith("sha1$"))
        self.assertTrue(verify_password("hunter2", encoded))
        self.assertFalse(verify_password("wrong", encoded))
        self.assertTrue(needs_upgrade(encoded))

    def test_modern_round_trip(self):
        encoded = hash_password("hunter2", iterations=1_000)
        self.assertTrue(verify_password("hunter2", encoded))
        self.assertFalse(verify_password("wrong", encoded))
        self.assertFalse(needs_upgrade(encoded))

    def test_garbage_hash_rejected(self):
        self.assertFalse(verify_password("x", "not-a-real-hash"))
        self.assertFalse(verify_password("x", ""))


class MigrationFlowTests(unittest.TestCase):
    def test_legacy_state_only_touches_old_store(self):
        legacy, new, manager = build_manager()
        manager.put_credential("alice", "pw", "id-alice")
        self.assertTrue(legacy.exists("alice"))
        self.assertFalse(new.exists("alice"))
        result = manager.authenticate("alice", "pw")
        self.assertTrue(result.success)
        self.assertFalse(result.fallback_used)

    def test_dual_write_populates_both_stores(self):
        legacy, new, manager = build_manager()
        manager.enable_dual_write()
        manager.put_credential("alice", "pw", "id-alice")
        self.assertTrue(legacy.exists("alice"))
        self.assertTrue(new.exists("alice"))

    def test_cutover_requires_synced_stores(self):
        legacy, new, manager = build_manager()
        manager.enable_dual_write()
        manager.put_credential("alice", "pw", "id-alice")
        legacy.put("bob", CredentialRecord("id-bob", hash_legacy("pw"), "id-bob"))
        with self.assertRaises(MigrationError):
            manager.cutover()

    def test_backfill_then_cutover(self):
        legacy, new, manager = build_manager()
        manager.enable_dual_write()
        manager.put_credential("alice", "pw", "id-alice")
        report = manager.backfill_from_legacy()
        self.assertTrue(report.ready)
        manager.cutover()
        self.assertEqual(manager.state, MigrationState.DUAL_READ)


class DualReadTests(unittest.TestCase):
    def _cutover_manager(self, grace=7_200.0):
        legacy, new, manager = build_manager(grace_seconds=grace)
        manager.enable_dual_write()
        manager.put_credential("alice", "pw", "id-alice")
        manager.backfill_from_legacy()
        manager.cutover()
        return legacy, new, manager

    def test_new_store_authenticates(self):
        legacy, new, manager = self._cutover_manager()
        result = manager.authenticate("alice", "pw")
        self.assertTrue(result.success)
        self.assertFalse(result.fallback_used)

    def test_legacy_hash_lazily_upgraded(self):
        legacy, new, manager = self._cutover_manager()
        # Simulate an entry backfilled from the old store: it keeps the
        # legacy hash until first successful login.
        legacy.put("carol", CredentialRecord("id-carol", hash_legacy("pw"), "id-carol"))
        report = manager.backfill_from_legacy()
        self.assertTrue(report.ready)
        self.assertTrue(needs_upgrade(new.get("carol").password_hash))
        result = manager.authenticate("carol", "pw")
        self.assertTrue(result.success)
        self.assertFalse(needs_upgrade(new.get("carol").password_hash))
        self.assertEqual(manager.metrics.legacy_hash_upgraded, 1)

    def test_legacy_fallback_within_grace(self):
        legacy, new, manager = self._cutover_manager()
        new.delete("alice")
        result = manager.authenticate("alice", "pw")
        self.assertTrue(result.success)
        self.assertTrue(result.fallback_used)
        self.assertEqual(manager.metrics.legacy_fallback_used, 1)
        # Successful fallback heals the new store.
        self.assertTrue(new.exists("alice"))

    def test_legacy_fallback_rejected_after_grace(self):
        legacy, new, manager = self._cutover_manager(grace=0.0)
        new.delete("alice")
        self.assertTrue(manager.maybe_expire_grace())
        result = manager.authenticate("alice", "pw")
        self.assertFalse(result.success)
        self.assertEqual(result.reason, "unknown_user")

    def test_grace_window_is_two_hours(self):
        legacy, new, manager = self._cutover_manager(grace=7_200.0)
        self.assertAlmostEqual(manager.grace_remaining(), 7_200.0, delta=0.1)

    def test_bad_password_counts_as_failure(self):
        legacy, new, manager = self._cutover_manager()
        result = manager.authenticate("alice", "nope")
        self.assertFalse(result.success)
        self.assertEqual(result.reason, "bad_password")
        self.assertEqual(manager.metrics.auth_failure, 1)

    def test_unknown_user_failure(self):
        legacy, new, manager = self._cutover_manager()
        result = manager.authenticate("ghost", "pw")
        self.assertFalse(result.success)
        self.assertEqual(result.reason, "unknown_user")

    def test_expected_identity_mismatch_rejected(self):
        legacy, new, manager = self._cutover_manager()
        result = manager.authenticate("alice", "pw", expected_identity="id-attacker")
        self.assertFalse(result.success)
        self.assertEqual(result.reason, "identity_mismatch")
        self.assertEqual(manager.metrics.identity_mismatch, 1)

    def test_cross_store_identity_mapping_mismatch_rejected(self):
        legacy, new, manager = self._cutover_manager()
        new.put("alice", CredentialRecord(
            "id-attacker", new.get("alice").password_hash, "id-attacker"
        ))
        result = manager.authenticate("alice", "pw")
        self.assertFalse(result.success)
        self.assertEqual(result.reason, "identity_mismatch")
        self.assertEqual(manager.metrics.identity_mismatch, 1)


if __name__ == "__main__":
    unittest.main()
