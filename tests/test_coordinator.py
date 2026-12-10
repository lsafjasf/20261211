from __future__ import annotations

import unittest
import threading
from dataclasses import replace

from object_migration import (
    BandwidthGovernor,
    ConcurrentVersionChange,
    EndpointUnavailable,
    InMemoryEndpoint,
    ObjectMigrationCoordinator,
    ReadEndpoint,
    VersionMismatch,
    checksum,
)


class FakeClock:
    def __init__(self) -> None:
        self.now = 0.0

    def clock(self) -> float:
        return self.now

    def sleep(self, seconds: float) -> None:
        self.now += seconds


class CoordinatorTests(unittest.TestCase):
    def setUp(self) -> None:
        self.source = InMemoryEndpoint("source")
        self.target = InMemoryEndpoint("target")
        self.coordinator = ObjectMigrationCoordinator(
            self.source, self.target, migration_id="m1"
        )
        self.source.put("photos/a.jpg", b"version-one", logical_version="v1")
        self.coordinator.track("photos/a.jpg")

    def test_successful_write_exists_on_both_endpoints(self) -> None:
        version = self.coordinator.write("photos/a.jpg", b"version-two")
        result = self.coordinator.read("photos/a.jpg")

        self.assertEqual(result.data, b"version-two")
        self.assertEqual(result.logical_version, version)
        self.assertEqual(result.served_by, "target")
        self.assertEqual(
            self.source.current("photos/a.jpg").logical_version, version
        )
        self.assertEqual(
            self.target.current("photos/a.jpg").logical_version, version
        )

    def test_partial_write_is_not_acknowledged_and_retry_is_idempotent(self) -> None:
        self.target.available = False
        with self.assertRaises(EndpointUnavailable):
            self.coordinator.write(
                "photos/a.jpg", b"version-two", logical_version="v2"
            )

        self.assertEqual(self.coordinator.stats().acknowledged_writes, 0)
        self.assertEqual(self.coordinator.read("photos/a.jpg").data, b"version-one")

        self.target.available = True
        version = self.coordinator.write(
            "photos/a.jpg", b"version-two", logical_version="v2"
        )
        self.assertEqual(version, "v2")
        self.assertEqual(self.coordinator.read("photos/a.jpg").data, b"version-two")
        self.assertEqual(
            self.source.current("photos/a.jpg").logical_version, "v2"
        )
        self.assertEqual(
            self.target.current("photos/a.jpg").logical_version, "v2"
        )

    def test_migrate_verifies_then_switches_exactly_that_object(self) -> None:
        report = self.coordinator.migrate("photos/a.jpg")
        result = self.coordinator.read("photos/a.jpg")

        self.assertEqual(result.served_by, "target")
        self.assertEqual(result.logical_version, "v1")
        self.assertEqual(result.data, b"version-one")
        self.assertEqual(report.bytes_copied, len(b"version-one"))
        self.assertGreaterEqual(report.switch_latency_ms, 0)
        self.assertEqual(
            self.coordinator.manifest("photos/a.jpg").read_endpoint,
            ReadEndpoint.TARGET,
        )

    def test_rollback_keeps_revisions_and_routes_to_source(self) -> None:
        self.coordinator.migrate("photos/a.jpg")
        self.coordinator.rollback("photos/a.jpg")
        result = self.coordinator.read("photos/a.jpg")
        self.assertEqual(result.served_by, "source")
        self.assertEqual(result.data, b"version-one")
        self.assertIsNotNone(self.target.current("photos/a.jpg"))

    def test_source_change_during_copy_prevents_cutover(self) -> None:
        source = self.source
        key = "large.bin"
        source.put(key, b"a" * 17, logical_version="old")
        coordinator = ObjectMigrationCoordinator(source, self.target, migration_id="m2")
        coordinator.track(key)

        class RacingGovernor:
            def consume(self, size: int) -> None:
                source.put(key, b"b" * 17, logical_version="new")

        coordinator.governor = RacingGovernor()  # type: ignore[assignment]
        with self.assertRaises(ConcurrentVersionChange):
            coordinator.migrate(key)
        self.assertEqual(
            coordinator.manifest(key).read_endpoint, ReadEndpoint.SOURCE
        )
        self.assertEqual(coordinator.read(key).data, b"a" * 17)

    def test_old_snapshot_never_overwrites_newer_target_revision(self) -> None:
        key = "photos/a.jpg"
        self.target.put(key, b"target-newer", logical_version="v2")
        with self.assertRaises(ConcurrentVersionChange):
            self.coordinator.migrate(key)
        self.assertEqual(self.target.current(key).data, b"target-newer")
        self.assertEqual(self.coordinator.read(key).data, b"version-one")

    def test_mismatched_target_revision_is_never_returned(self) -> None:
        self.coordinator.migrate("photos/a.jpg")
        entry = self.coordinator.manifest("photos/a.jpg")
        assert entry.target is not None
        poisoned = replace(
            entry.target,
            logical_version="wrong",
            data=b"wrong-version",
            content_checksum=checksum(b"wrong-version"),
            size=len(b"wrong-version"),
        )
        self.target._by_version[("photos/a.jpg", entry.target.version_id)] = poisoned

        with self.assertRaises(VersionMismatch):
            self.coordinator.read("photos/a.jpg")
        stats = self.coordinator.stats()
        self.assertEqual(stats.wrong_version_reads, 0)
        self.assertEqual(stats.version_verification_failures, 1)

    def test_target_outage_falls_back_to_identical_source_revision(self) -> None:
        self.coordinator.migrate("photos/a.jpg")
        self.target.available = False
        result = self.coordinator.read("photos/a.jpg")
        self.assertTrue(result.fallback)
        self.assertEqual(result.served_by, "source")
        self.assertEqual(result.data, b"version-one")
        self.assertEqual(self.coordinator.stats().safe_fallbacks, 1)

    def test_bandwidth_governor_caps_background_to_eighty_percent(self) -> None:
        fake = FakeClock()
        governor = BandwidthGovernor(
            100 * 1024 * 1024,
            foreground_reserve_ratio=0.20,
            clock=fake.clock,
            sleep=fake.sleep,
        )
        self.assertEqual(governor.foreground_reserve_ratio, 0.20)
        self.assertEqual(governor.background_bytes_per_second, 80 * 1024 * 1024)

        governor.consume(80 * 1024 * 1024)
        governor.consume(80 * 1024 * 1024)
        self.assertAlmostEqual(fake.now, 1.0, places=6)

    def test_large_copy_does_not_block_writes_to_other_objects(self) -> None:
        key = "large.bin"
        self.source.put(key, b"large-object", logical_version="large-v1")
        self.coordinator.track(key)
        entered = threading.Event()
        release = threading.Event()

        class BlockingGovernor:
            def consume(self, size: int) -> None:
                entered.set()
                if not release.wait(2):
                    raise TimeoutError("test did not release the copier")

        self.coordinator.governor = BlockingGovernor()  # type: ignore[assignment]
        worker = threading.Thread(target=self.coordinator.migrate, args=(key,))
        worker.start()
        try:
            self.assertTrue(entered.wait(2))
            version = self.coordinator.write("other/object", b"not-blocked")
            self.assertEqual(
                self.coordinator.read("other/object").logical_version, version
            )
        finally:
            release.set()
            worker.join(2)
        self.assertFalse(worker.is_alive())


if __name__ == "__main__":
    unittest.main()
