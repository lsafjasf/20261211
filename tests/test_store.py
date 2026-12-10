import unittest

from account_migration.store import AccountStore, CrossAccountAccessError


class AccountStoreTest(unittest.TestCase):
    def test_namespaces_are_strictly_separate(self) -> None:
        store = AccountStore("source")
        store.put("acct-a", "same-key", b"a")
        store.put("acct-b", "same-key", b"b")
        self.assertEqual(store.get("acct-a", "acct-a", "same-key"), b"a")
        self.assertEqual(store.get("acct-b", "acct-b", "same-key"), b"b")

    def test_cross_account_read_fails_closed(self) -> None:
        store = AccountStore("source")
        store.put("acct-b", "secret", b"b")
        with self.assertRaises(CrossAccountAccessError):
            store.get("acct-a", "acct-b", "secret")

    def test_snapshot_cannot_import_a_foreign_row(self) -> None:
        target = AccountStore("target")
        source = AccountStore("source")
        source.put("acct-b", "secret", b"b")
        with self.assertRaises(CrossAccountAccessError):
            target.replace_account("acct-a", source.snapshot("acct-b"))


if __name__ == "__main__":
    unittest.main()
