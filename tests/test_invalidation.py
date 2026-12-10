"""批次独立失效、零跨批次污染、3 秒收敛的验证。"""

import time
import unittest

from gencache import GenerationCache

CONVERGENCE_BUDGET_SEC = 3.0


class IndependentInvalidationTest(unittest.TestCase):
    def setUp(self):
        self.cache = GenerationCache()

    def test_same_key_coexists_across_batches(self):
        g1 = self.cache.advance_generation("svc")
        g2 = self.cache.advance_generation("svc")
        self.cache.put("svc", "k", "v1", generation=g1)
        self.cache.put("svc", "k", "v2", generation=g2)
        self.assertEqual(self.cache.get("svc", "k", g1), "v1")
        self.assertEqual(self.cache.get("svc", "k", g2), "v2")
        # 默认读当前代际
        self.assertEqual(self.cache.get("svc", "k"), "v2")

    def test_invalidate_only_target_batch(self):
        g1 = self.cache.advance_generation("svc")
        g2 = self.cache.advance_generation("svc")
        self.cache.put("svc", "a", 1, generation=g1)
        self.cache.put("svc", "a", 2, generation=g2)
        self.assertEqual(self.cache.invalidate("svc", g1), 1)
        self.assertIsNone(self.cache.get("svc", "a", g1))
        self.assertEqual(self.cache.get("svc", "a", g2), 2)

    def test_zero_cross_batch_pollution(self):
        batches = [self.cache.advance_generation("svc") for _ in range(3)]
        expected = {}
        for gen in batches:
            for i in range(500):
                key = f"key-{i}"
                value = f"gen{gen}-val{i}"
                self.cache.put("svc", key, value, generation=gen)
                expected[(gen, key)] = value
        victim = batches[1]
        self.cache.invalidate("svc", victim)
        for (gen, key), value in expected.items():
            actual = self.cache.get("svc", key, gen)
            if gen == victim:
                self.assertIsNone(actual)
            else:
                self.assertEqual(actual, value, f"跨批次污染: gen={gen} key={key}")

    def test_services_are_isolated(self):
        g = self.cache.advance_generation("svc-a")
        self.cache.advance_generation("svc-b")
        self.cache.put("svc-a", "k", "a")
        self.cache.put("svc-b", "k", "b")
        self.cache.invalidate("svc-a", g)
        self.assertIsNone(self.cache.get("svc-a", "k"))
        self.assertEqual(self.cache.get("svc-b", "k"), "b")

    def test_convergence_within_3_seconds(self):
        gen = self.cache.advance_generation("svc")
        for i in range(10_000):
            self.cache.put("svc", f"k{i}", i, generation=gen)
        start = time.monotonic()
        self.cache.invalidate("svc", gen)
        misses = sum(self.cache.get("svc", f"k{i}", gen) is None for i in range(10_000))
        elapsed = time.monotonic() - start
        self.assertEqual(misses, 10_000)
        self.assertLess(elapsed, CONVERGENCE_BUDGET_SEC)

    def test_write_to_tombstoned_generation_rejected(self):
        gen = self.cache.advance_generation("svc")
        self.cache.invalidate("svc", gen)
        self.assertFalse(self.cache.put("svc", "k", "v", generation=gen))
        self.assertIsNone(self.cache.get("svc", "k", gen))

    def test_double_invalidate_is_idempotent(self):
        gen = self.cache.advance_generation("svc")
        self.cache.put("svc", "k", "v", generation=gen)
        self.assertEqual(self.cache.invalidate("svc", gen), 1)
        self.assertEqual(self.cache.invalidate("svc", gen), 0)
        self.assertTrue(self.cache.is_invalidated("svc", gen))


if __name__ == "__main__":
    unittest.main()
