import unittest

from load_shed.cache import BoundedLRUCache
from load_shed.levels import Level


class BoundedLRUCacheTest(unittest.TestCase):
    def test_hard_budget_never_exceeded(self) -> None:
        cache = BoundedLRUCache(1000)
        for index in range(50):
            cache.put(index, index, 100)
            self.assertLessEqual(cache.used_bytes, 1000)

    def test_lru_recency_tracking(self) -> None:
        cache = BoundedLRUCache(300)
        cache.put("a", 1, 100)
        cache.put("b", 2, 100)
        cache.get("a")
        cache.put("c", 3, 100)
        cache.put("d", 4, 100)
        self.assertIsNone(cache.get("b"))
        self.assertIsNotNone(cache.get("a"))

    def test_protected_keys_survive_pressure_trim(self) -> None:
        cache = BoundedLRUCache(1000)
        for index in range(10):
            cache.put(index, index, 100)
        cache.mark_protected(0)
        released = cache.trim_for_level(Level.CRITICAL)
        self.assertGreater(released, 0)
        self.assertIsNotNone(cache.get(0))

    def test_dynamic_budget_shrinks_and_restores(self) -> None:
        cache = BoundedLRUCache(1000)
        for index in range(10):
            cache.put(index, index, 100)
        cache.set_budget(400)
        self.assertLessEqual(cache.used_bytes, 400)
        cache.restore_budget()
        self.assertEqual(cache.max_bytes, 1000)

    def test_hit_rate_stats(self) -> None:
        cache = BoundedLRUCache(1000)
        cache.put("k", "v", 100)
        cache.get("k")
        cache.get("missing")
        self.assertAlmostEqual(cache.hit_rate(), 0.5)

    def test_oversized_entry_rejected(self) -> None:
        cache = BoundedLRUCache(100)
        with self.assertRaises(ValueError):
            cache.put("big", "x", 200)


if __name__ == "__main__":
    unittest.main()
