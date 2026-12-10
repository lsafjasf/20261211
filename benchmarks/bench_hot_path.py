"""热点路径基准：get/put 的 p99 延迟不得超过 90 ms。

用法: python3 benchmarks/bench_hot_path.py [key_count] [ops]
"""

import statistics
import sys
import time

sys.path.insert(0, __file__.rsplit("/", 2)[0])  # 允许直接以脚本方式运行

from gencache import GenerationCache

P99_BUDGET_MS = 90.0


def percentile(samples, pct):
    ordered = sorted(samples)
    rank = max(1, round(len(ordered) * pct / 100))
    return ordered[min(rank, len(ordered)) - 1]


def run_benchmark(key_count=100_000, ops=200_000):
    cache = GenerationCache()
    gen = cache.advance_generation("svc")
    for i in range(key_count):
        cache.put("svc", f"key-{i}", f"value-{i}", generation=gen)

    get_samples = []
    for i in range(ops):
        key = f"key-{i % key_count}"
        start = time.perf_counter_ns()
        cache.get("svc", key)
        get_samples.append((time.perf_counter_ns() - start) / 1e6)

    put_samples = []
    for i in range(ops // 10):
        start = time.perf_counter_ns()
        cache.put("svc", f"key-{i % key_count}", f"value-{i}", generation=gen)
        put_samples.append((time.perf_counter_ns() - start) / 1e6)

    report = {
        "get_p50_ms": percentile(get_samples, 50),
        "get_p99_ms": percentile(get_samples, 99),
        "get_mean_ms": statistics.fmean(get_samples),
        "put_p50_ms": percentile(put_samples, 50),
        "put_p99_ms": percentile(put_samples, 99),
        "put_mean_ms": statistics.fmean(put_samples),
    }
    return report


def main():
    key_count = int(sys.argv[1]) if len(sys.argv) > 1 else 100_000
    ops = int(sys.argv[2]) if len(sys.argv) > 2 else 200_000
    report = run_benchmark(key_count, ops)
    for name, value in report.items():
        print(f"{name:14s} {value:.6f}")
    worst = max(report["get_p99_ms"], report["put_p99_ms"])
    status = "PASS" if worst <= P99_BUDGET_MS else "FAIL"
    print(f"p99 budget {P99_BUDGET_MS:.0f} ms -> worst {worst:.6f} ms [{status}]")
    return 0 if status == "PASS" else 1


if __name__ == "__main__":
    sys.exit(main())
