import threading
import time
import unittest

from credmigration.manager import CredentialMigrationManager
from credmigration.stores import CredentialStore


class ConcurrencyTests(unittest.TestCase):
    def test_concurrent_logins_keep_state_consistent(self):
        manager = CredentialMigrationManager(
            CredentialStore("legacy"),
            CredentialStore("new"),
            grace_seconds=7_200.0,
            pbkdf2_iterations=500,
        )
        manager.enable_dual_write()
        for index in range(100):
            manager.put_credential(f"u{index}", "pw", f"id{index}")
        manager.backfill_from_legacy()
        manager.cutover()

        errors: list[str] = []

        def worker() -> None:
            for _ in range(50):
                for index in range(100):
                    result = manager.authenticate(f"u{index}", "pw")
                    if not result.success or result.identity != f"id{index}":
                        errors.append(str(result))

        threads = [threading.Thread(target=worker) for _ in range(8)]
        start = time.perf_counter()
        for thread in threads:
            thread.start()
        for thread in threads:
            thread.join()
        self.assertLess(time.perf_counter() - start, 30.0)
        self.assertEqual(errors, [])
        self.assertEqual(manager.metrics.auth_failure, 0)
        self.assertEqual(manager.metrics.identity_mismatch, 0)


if __name__ == "__main__":
    unittest.main()
