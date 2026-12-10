from __future__ import annotations

import tempfile
import unittest
from pathlib import Path

from lsmguard import EngineOptions, LSMEngine


class CorrectnessTests(unittest.TestCase):
    def setUp(self) -> None:
        self._temp = tempfile.TemporaryDirectory()
        self.root = Path(self._temp.name)
        self.options = EngineOptions(auto_repair=False, block_size=8192)

    def tearDown(self) -> None:
        self._temp.cleanup()

    def test_flush_reopen_and_tombstone(self) -> None:
        engine = LSMEngine(self.root, self.options)
        engine.put(b"a", b"1")
        engine.put(b"b", b"2")
        engine.flush()
        engine.put(b"a", b"3")
        engine.delete(b"b")
        engine.close()

        engine = LSMEngine(self.root, self.options)
        self.assertEqual(engine.get(b"a"), b"3")
        self.assertIsNone(engine.get(b"b"))
        self.assertIsNone(engine.get(b"missing"))
        engine.close()

    def test_wal_replay_preserves_unflushed_writes(self) -> None:
        engine = LSMEngine(self.root, self.options)
        for index in range(50):
            engine.put(f"k{index:03d}".encode(), f"v{index}".encode())
        engine.close()

        engine = LSMEngine(self.root, self.options)
        for index in range(50):
            self.assertEqual(engine.get(f"k{index:03d}".encode()), f"v{index}".encode())
        engine.close()

    def test_newest_table_wins_and_delete_is_durable(self) -> None:
        engine = LSMEngine(self.root, self.options)
        engine.put(b"key", b"old")
        engine.flush()
        engine.put(b"key", b"new")
        engine.flush()
        engine.delete(b"key")
        engine.flush()
        self.assertIsNone(engine.get(b"key"))
        engine.close()

        engine = LSMEngine(self.root, self.options)
        self.assertIsNone(engine.get(b"key"))
        engine.close()

    def test_empty_key_is_rejected_without_wal_damage(self) -> None:
        engine = LSMEngine(self.root, self.options)
        with self.assertRaises(ValueError):
            engine.put(b"", b"value")
        engine.put(b"ok", b"value")
        engine.flush()
        self.assertEqual(engine.get(b"ok"), b"value")
        engine.close()

    def test_bulk_load_last_duplicate_wins(self) -> None:
        engine = LSMEngine(self.root, self.options)
        engine.bulk_load([(b"key", b"old"), (b"key", b"new")])
        self.assertEqual(engine.get(b"key"), b"new")
        engine.close()


if __name__ == "__main__":
    unittest.main()
