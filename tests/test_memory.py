"""64 MB 额外内存上限与淘汰行为的验证。"""

import unittest

from gencache import DEFAULT_MAX_MEMORY_BYTES, GenerationCache


class MemoryCapTest(unittest.TestCase):
    def test_default_cap_is_64mb(self):
        self.assertEqual(DEFAULT_MAX_MEMORY_BYTES, 64 * 1024 * 1024)
        self.assertEqual(GenerationCache().max_memory_bytes, 64 * 1024 * 1024)

    def test_cap_enforced_with_oldest_evicted(self):
        cap = 64 * 1024  # 缩小上限便于测试，语义与 64 MB 相同
        cache = GenerationCache(max_memory_bytes=cap)
        gen = cache.advance_generation("svc")
        payload = "x" * 1024
        for i in range(200):
            cache.put("svc", f"k{i}", payload, generation=gen)
        self.assertLessEqual(cache.used_bytes, cap)
        # 最旧的键先被淘汰，最新的仍在
        self.assertIsNone(cache.get("svc", "k0", gen))
        self.assertEqual(cache.get("svc", "k199", gen), payload)

    def test_pressure_triggers_forced_sweep_first(self):
        cap = 64 * 1024
        cache = GenerationCache(max_memory_bytes=cap, sweep_defer_sec=3600)
        dead = cache.advance_generation("svc")
        payload = "x" * 1024
        for i in range(40):  # ~53 KB，低于上限，不会被写入时淘汰
            cache.put("svc", f"dead-{i}", payload, generation=dead)
        cache.invalidate("svc", dead)

        live = cache.advance_generation("svc")
        for i in range(20):  # 累计超上限，触发强制清扫墓碑代际
            cache.put("svc", f"live-{i}", payload, generation=live)
        # 未到期墓碑代际被提前回收，活键全部保留
        self.assertEqual(cache.stats().swept_keys, 40)
        for i in range(20):
            self.assertEqual(cache.get("svc", f"live-{i}", live), payload)
        self.assertLessEqual(cache.used_bytes, cap)

    def test_used_bytes_never_exceeds_cap_under_churn(self):
        cap = 128 * 1024
        cache = GenerationCache(max_memory_bytes=cap)
        gen = cache.advance_generation("svc")
        for round_no in range(5):
            for i in range(100):
                cache.put("svc", f"r{round_no}-k{i}", "y" * 2048, generation=gen)
            self.assertLessEqual(cache.used_bytes, cap)


if __name__ == "__main__":
    unittest.main()
