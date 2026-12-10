"""旧批次物理扫描可延后 30 秒、到期自动回收的验证。"""

import time
import unittest

from gencache import GenerationCache, Sweeper


class FakeClock:
    def __init__(self):
        self.now = 0.0

    def __call__(self):
        return self.now

    def advance(self, seconds):
        self.now += seconds


class DeferredSweepTest(unittest.TestCase):
    def test_sweep_deferred_up_to_30_seconds(self):
        clock = FakeClock()
        cache = GenerationCache(time_fn=clock)
        gen = cache.advance_generation("svc")
        cache.put("svc", "k", "v", generation=gen)
        cache.invalidate("svc", gen)

        clock.advance(29.9)  # 延后窗口内：不物理删除，但读已失效
        self.assertEqual(cache.sweep(), 0)
        self.assertIsNone(cache.get("svc", "k", gen))
        self.assertEqual(cache.stats().entries, 1)

        clock.advance(0.2)  # 超过 30 秒：物理回收
        self.assertEqual(cache.sweep(), 1)
        self.assertEqual(cache.stats().entries, 0)

    def test_force_sweep_ignores_defer(self):
        cache = GenerationCache()
        gen = cache.advance_generation("svc")
        cache.put("svc", "k", "v", generation=gen)
        cache.invalidate("svc", gen)
        self.assertEqual(cache.sweep(force=True), 1)
        self.assertEqual(cache.stats().entries, 0)

    def test_tombstone_survives_sweep(self):
        cache = GenerationCache()
        gen = cache.advance_generation("svc")
        cache.put("svc", "k", "v", generation=gen)
        cache.invalidate("svc", gen)
        cache.sweep(force=True)
        # 物理清理后，迟到的读/写仍被拒绝
        self.assertIsNone(cache.get("svc", "k", gen))
        self.assertFalse(cache.put("svc", "k", "v2", generation=gen))

    def test_background_sweeper_reclaims_memory(self):
        cache = GenerationCache(sweep_defer_sec=0.05)
        gen = cache.advance_generation("svc")
        for i in range(100):
            cache.put("svc", f"k{i}", "x" * 100, generation=gen)
        cache.invalidate("svc", gen)
        with Sweeper(cache, interval_sec=0.02):
            deadline = time.monotonic() + 5.0
            while cache.stats().entries > 0 and time.monotonic() < deadline:
                time.sleep(0.01)
        self.assertEqual(cache.stats().entries, 0)
        self.assertEqual(cache.stats().swept_keys, 100)


if __name__ == "__main__":
    unittest.main()
