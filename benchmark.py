"""Measure the published budgets on a 200k-record dataset.

Run with: python3 benchmark.py
"""

from __future__ import annotations

import os
import random
import tempfile
import time

from sparse_index import SparseIndexReader, build, load_index
from sparse_index.baseline import flat_entries_from_loaded

RECORD_COUNT = 200_000
RECORDS_PER_BLOCK = 64
SAMPLE_SIZE = 10_000


def percentile(values: list[float], p: float) -> float:
    ordered = sorted(values)
    index = min(len(ordered) - 1, int(p * len(ordered)))
    return ordered[index]


def main() -> None:
    records = [
        (f"key{i:08d}".encode(), f"value{i:08d}".encode())
        for i in range(RECORD_COUNT)
    ]
    with tempfile.TemporaryDirectory() as directory:
        data_path = os.path.join(directory, "data.bin")
        index_path = os.path.join(directory, "index.bin")
        built = build(
            records,
            data_path,
            index_path,
            records_per_block=RECORDS_PER_BLOCK,
        )
        reader = SparseIndexReader(data_path, index_path)
        loaded = reader.index
        flat = flat_entries_from_loaded(loaded)

        rng = random.Random(20261211)
        samples = rng.sample(range(RECORD_COUNT), SAMPLE_SIZE)
        latencies: list[float] = []
        multi_scanned = 0
        flat_scanned = 0
        hits = 0
        for sample in samples:
            key, expected = records[sample]
            start = time.perf_counter()
            outcome = reader.get(key)
            latencies.append((time.perf_counter() - start) * 1_000.0)
            if outcome.found and outcome.value == expected:
                hits += 1
            multi_scanned += reader.index.entries_scanned
            flat.locate(key)
            flat_scanned += flat.entries_scanned

        data_size = os.path.getsize(data_path)
        index_size = os.path.getsize(index_path)
        print("=== dataset ===")
        print(f"records                 : {RECORD_COUNT}")
        print(f"blocks / sparse entries : {built.entry_count}")
        print(f"index levels            : {built.levels}")
        print(f"index pages             : {len(built.pages)} "
              f"(leaf={built.leaf_count}, fanout={built.fanout})")
        print()
        print("=== budgets ===")
        print(f"p50 latency (ms)        : {percentile(latencies, 0.50):.4f}")
        print(f"p99 latency (ms)        : {percentile(latencies, 0.99):.4f} "
              f"(budget <= 100)")
        print(f"max latency (ms)        : {max(latencies):.4f}")
        print(f"healthy hit rate        : {hits / SAMPLE_SIZE:.2%} "
              f"(budget 100%)")
        overhead = multi_scanned / flat_scanned - 1.0
        print(f"scan-volume overhead    : {overhead:.2%} "
              f"(budget <= 15%)")
        ratio = index_size / data_size
        print(f"index/data size ratio   : {ratio:.2%} "
              f"(budget <= 5%)")
        print(f"data size / index size  : {data_size} / {index_size} bytes")


if __name__ == "__main__":
    main()
