"""Order / duplication / concurrency stability of the joint result."""

from __future__ import annotations

import random
import unittest

from verifier import ConcurrentVerifier, JointVerifier, default_chain

from .helpers import build_streams, corrupt_payload, flatten


def run(blocks, workers, expected=None):
    joint = JointVerifier(default_chain(), expected_sequences=expected)
    return ConcurrentVerifier(joint, workers=workers).verify_stream(iter(blocks))


class ShuffleStabilityTest(unittest.TestCase):
    """Combined consistency must be 100%: every shuffled, concurrently
    verified permutation of the same block set yields the identical joint
    digest and verdict."""

    def test_shuffled_order_gives_identical_joint_result(self):
        streams = build_streams(num_streams=6, blocks_per_stream=40)
        expected = {sid: len(bs) for sid, bs in streams.items()}
        base = flatten(streams)
        reference = run(base, workers=1, expected=expected)
        self.assertEqual(reference.verdict, "PASS")
        trials = 40
        mismatches = 0
        for seed in range(trials):
            shuffled = list(base)
            random.Random(seed).shuffle(shuffled)
            result = run(shuffled, workers=2 + seed % 8, expected=expected)
            if (result.verdict, result.digest) != (reference.verdict, reference.digest):
                mismatches += 1
        consistency = (trials - mismatches) / trials
        self.assertEqual(consistency, 1.0, f"consistency {consistency:.2%} < 100%")

    def test_duplicates_do_not_change_accepted_set(self):
        streams = build_streams(num_streams=3, blocks_per_stream=20)
        expected = {sid: len(bs) for sid, bs in streams.items()}
        base = flatten(streams)
        reference = run(base, workers=4, expected=expected)
        rng = random.Random(7)
        duplicated = []
        for block in base:
            duplicated.append(block)
            if rng.random() < 0.3:
                duplicated.extend([block] * rng.randint(1, 3))
        rng.shuffle(duplicated)
        result = run(duplicated, workers=8, expected=expected)
        self.assertEqual(result.verdict, "PASS_WITH_DUPLICATES")
        self.assertEqual(result.accepted, reference.accepted)
        self.assertGreater(result.duplicate_count, 0)

    def test_missing_blocks_classified_stably(self):
        streams = build_streams(num_streams=4, blocks_per_stream=25)
        expected = {sid: len(bs) for sid, bs in streams.items()}
        base = flatten(streams)
        dropped = {b.block_id for b in base if b.sequence in (3, 17)}
        partial = [b for b in base if b.block_id not in dropped]
        digests = set()
        for seed in range(10):
            shuffled = list(partial)
            random.Random(seed).shuffle(shuffled)
            result = run(shuffled, workers=6, expected=expected)
            self.assertEqual(result.verdict, "FAIL")
            self.assertEqual(len(result.missing), 8)  # 2 per stream x 4 streams
            digests.add(result.digest)
        self.assertEqual(len(digests), 1)

    def test_conflicting_content_is_order_independent(self):
        streams = build_streams(num_streams=1, blocks_per_stream=5)
        block = streams["stream-000"][2]
        evil = corrupt_payload(block)  # same key, integrity mismatch
        others = [b for b in streams["stream-000"] if b.block_id != block.block_id]
        outcomes = set()
        for order in ([block, evil], [evil, block]):
            for seed in range(5):
                batch = others + list(order)
                random.Random(seed).shuffle(batch)
                result = run(batch, workers=4)
                outcomes.add((result.verdict, result.digest))
        self.assertEqual(len(outcomes), 1)
        self.assertEqual(outcomes.pop()[0], "FAIL")


if __name__ == "__main__":
    unittest.main()
