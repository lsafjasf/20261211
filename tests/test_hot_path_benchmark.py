"""热点 p99 <= 90 ms 的回归测试（小规模采样，余量充足）。"""

import unittest

from benchmarks.bench_hot_path import P99_BUDGET_MS, run_benchmark


class HotPathBenchmarkTest(unittest.TestCase):
    def test_p99_within_budget(self):
        report = run_benchmark(key_count=20_000, ops=50_000)
        self.assertLessEqual(report["get_p99_ms"], P99_BUDGET_MS)
        self.assertLessEqual(report["put_p99_ms"], P99_BUDGET_MS)


if __name__ == "__main__":
    unittest.main()
