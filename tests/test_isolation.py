"""False-rejection rate and per-item failure isolation."""

from __future__ import annotations

import random
import unittest
import zlib

from verifier import (
    BlockStatus,
    ConcurrentVerifier,
    JointVerifier,
    VerificationChain,
    default_chain,
    make_block,
)
from verifier.layers import ChecksumLayer, DigestLayer, FormatLayer, SizeLayer

from .helpers import build_streams, corrupt_payload, flatten


class FalseRejectionTest(unittest.TestCase):
    """Valid blocks must essentially never be rejected (FRR < 0.01%)."""

    def test_valid_blocks_are_never_rejected(self):
        total = 20_000
        rng = random.Random(99)
        joint = JointVerifier(default_chain())
        rejected = 0
        for i in range(total):
            block = make_block("s", f"b-{i}", i, rng.randbytes(32))
            if joint.submit(block) is not BlockStatus.OK:
                rejected += 1
        frr = rejected / total
        self.assertLess(frr, 0.0001, f"false rejection rate {frr:.4%}")
        self.assertEqual(joint.finalize().verdict, "PASS")


class ExplodingLayer:
    """Layer that blows up on one specific block id."""

    name = "exploding"

    def check(self, block):
        if block.block_id == "poison":
            raise RuntimeError("boom")
        return None


class IsolationTest(unittest.TestCase):
    """A single failing item must not contaminate any other item."""

    def test_raising_layer_affects_only_the_poisoned_item(self):
        chain = VerificationChain(
            [FormatLayer(), SizeLayer(), ChecksumLayer(), DigestLayer(), ExplodingLayer()]
        )
        joint = JointVerifier(chain)
        blocks = [make_block("s", f"ok-{i}", i, b"data") for i in range(50)]
        blocks.insert(25, make_block("s", "poison", 25, b"data"))
        statuses = [joint.submit(b) for b in blocks]
        self.assertEqual(statuses[25], BlockStatus.CORRUPT)
        self.assertTrue(all(s is BlockStatus.OK for s in statuses[:25] + statuses[26:]))
        result = joint.finalize()
        self.assertEqual(result.verdict, "FAIL")
        self.assertEqual(len(result.accepted), 50)

    def test_corrupt_block_does_not_leak_into_neighbors(self):
        streams = build_streams(num_streams=2, blocks_per_stream=30)
        base = flatten(streams)
        victim = base[17]
        base[17] = corrupt_payload(victim)
        joint = JointVerifier(default_chain())
        verifier = ConcurrentVerifier(joint, workers=8)
        result = verifier.verify_stream(iter(base))
        self.assertEqual(result.verdict, "FAIL")
        self.assertEqual(len(result.corrupt), 1)
        self.assertEqual(result.corrupt[0].block_id, victim.block_id)
        self.assertEqual(len(result.accepted), len(base) - 1)

    def test_malformed_item_is_contained_as_error(self):
        joint = JointVerifier(default_chain())

        class Hostile:
            stream_id = "s"
            block_id = "hostile"
            sequence = 0
            payload = b"x"
            crc32 = zlib.crc32(b"x") & 0xFFFFFFFF

            @property
            def sha256(self):
                raise RuntimeError("hostile object")

        status = joint.submit(Hostile())
        self.assertEqual(status, BlockStatus.CORRUPT)  # chain contains the raise
        ok = make_block("s", "fine", 1, b"payload")
        self.assertEqual(joint.submit(ok), BlockStatus.OK)
        result = joint.finalize()
        self.assertEqual(len(result.accepted), 1)

    def test_internal_failure_isolated_to_single_item(self):
        joint = JointVerifier(default_chain())
        real_verify = joint._chain.verify

        def flaky_verify(block):
            if block.block_id == "unlucky":
                raise RuntimeError("internal glitch")
            return real_verify(block)

        joint._chain.verify = flaky_verify
        blocks = [make_block("s", f"ok-{i}", i, b"d") for i in range(10)]
        blocks.append(make_block("s", "unlucky", 10, b"d"))
        statuses = [joint.submit(b) for b in blocks]
        self.assertEqual(statuses[-1], BlockStatus.ERROR)
        self.assertTrue(all(s is BlockStatus.OK for s in statuses[:-1]))
        result = joint.finalize()
        self.assertEqual(result.error_count, 1)
        self.assertEqual(len(result.accepted), 10)


if __name__ == "__main__":
    unittest.main()
