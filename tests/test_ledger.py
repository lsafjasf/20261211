import unittest

from prefetch_runtime.ledger import IdempotencyLedger, MessageIdentity


class IdempotencyLedgerTests(unittest.TestCase):
    def test_first_delivery_records_and_redelivery_is_duplicate(self) -> None:
        ledger = IdempotencyLedger(ttl_seconds=3600)
        identity = MessageIdentity.from_message("msg-1", b"payload")

        is_duplicate, entry = ledger.begin_delivery(identity, now=0.0)
        self.assertFalse(is_duplicate)
        self.assertEqual(entry.delivery_count, 1)
        ledger.complete(identity, now=1.0)

        is_duplicate, entry = ledger.begin_delivery(identity, now=2.0)
        self.assertTrue(is_duplicate)
        self.assertEqual(entry.delivery_count, 2)
        self.assertTrue(ledger.is_completed(identity))
        self.assertEqual(ledger.duplicate_seen, 1)

    def test_content_hash_changes_identity(self) -> None:
        ledger = IdempotencyLedger()
        first = MessageIdentity.from_message("msg-1", b"one")
        second = MessageIdentity.from_message("msg-1", b"two")

        self.assertNotEqual(first.key, second.key)
        self.assertFalse(ledger.begin_delivery(first)[0])
        self.assertFalse(ledger.begin_delivery(second)[0])
        self.assertEqual(ledger.size(), 2)

    def test_expired_old_entries_are_removed_in_insertion_order(self) -> None:
        ledger = IdempotencyLedger(ttl_seconds=10.0)
        old = MessageIdentity.from_message("old", b"")
        new = MessageIdentity.from_message("new", b"")

        ledger.begin_delivery(old, now=0.0)
        ledger.begin_delivery(new, now=11.0)

        self.assertEqual(ledger.size(), 1)
        self.assertFalse(ledger.is_completed(old))
        self.assertFalse(ledger.is_completed(new))

    def test_max_entries_keeps_ledger_bounded(self) -> None:
        ledger = IdempotencyLedger(max_entries=3)
        for index in range(5):
            ledger.begin_delivery(MessageIdentity.from_message(f"msg-{index}", b""), now=float(index))

        self.assertEqual(ledger.size(), 3)


if __name__ == "__main__":
    unittest.main()
