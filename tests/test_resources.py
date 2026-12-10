"""Memory ceiling (96 MB) and throughput budget (<= 10% drop)."""

from __future__ import annotations

import gc
import random
import resource
import time
import unittest

from verifier import ConcurrentVerifier, JointVerifier, default_chain, make_block

MEMORY_LIMIT_BYTES = 96 * 1024 * 1024
THROUGHPUT_DROP_BUDGET = 0.10


def block_stream(count: int, payload_size: int, streams: int = 8):
    rng = random.Random(5)
    for i in range(count):
        yield make_block(
            f"stream-{i % streams:03d}", f"blk-{i:07d}", i // streams, rng.randbytes(payload_size)
        )


class MemoryTest(unittest.TestCase):
    def test_peak_memory_stays_under_96mb(self):
        before = resource.getrusage(resource.RUSAGE_SELF).ru_maxrss
        joint = JointVerifier(default_chain())
        verifier = ConcurrentVerifier(joint, workers=8)
        result = verifier.verify_stream(block_stream(100_000, payload_size=64))
        after = resource.getrusage(resource.RUSAGE_SELF).ru_maxrss
        self.assertEqual(result.verdict, "PASS")
        self.assertEqual(len(result.accepted), 100_000)
        delta = (after - before) * 1024  # ru_maxrss is KiB on Linux
        self.assertLess(delta, MEMORY_LIMIT_BYTES, f"peak delta {delta / 2**20:.1f} MiB")


class ThroughputTest(unittest.TestCase):
    def _measure(self, payload_size: int, count: int) -> float:
        blocks = list(block_stream(count, payload_size))

        def sequential():
            joint = JointVerifier(default_chain())
            start = time.perf_counter()
            for block in blocks:
                joint.submit(block)
            joint.finalize()
            return time.perf_counter() - start

        def concurrent():
            joint = JointVerifier(default_chain())
            verifier = ConcurrentVerifier(joint)
            start = time.perf_counter()
            verifier.verify_stream(iter(blocks))
            return time.perf_counter() - start

        sequential()
        concurrent()  # warmup
        # Interleave measurements so machine load hits both sides equally;
        # the median pair-ratio is robust against transient slowdowns.
        gc.collect()
        gc.disable()  # keep GC pauses out of the timed sections
        try:
            ratios = []
            for _ in range(7):
                seq_t = sequential()
                con_t = concurrent()
                ratios.append((con_t - seq_t) / seq_t)
        finally:
            gc.enable()
        ratios.sort()
        return ratios[len(ratios) // 2]

    def test_throughput_drop_within_budget(self):
        for payload_size, count in ((512, 150_000), (65536, 2000)):
            drop = self._measure(payload_size, count)
            self.assertLessEqual(
                drop,
                THROUGHPUT_DROP_BUDGET,
                f"payload={payload_size}B throughput drop {drop:.1%} > 10%",
            )


if __name__ == "__main__":
    unittest.main()
