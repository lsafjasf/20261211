import os
import random
import shutil
import tempfile
import unittest

from sparsefile import SparseFile, reorganize


class SparseFileCase(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.mkdtemp(prefix="sftest-")
        self.path = os.path.join(self.dir, "vol")

    def tearDown(self):
        shutil.rmtree(self.dir, ignore_errors=True)


class TestByteView(SparseFileCase):
    def test_random_ops_match_model(self):
        """Valid byte view must equal a plain bytearray model, always."""
        rng = random.Random(20261211)
        sf = SparseFile.create(self.path)
        model = bytearray()
        for step in range(600):
            op = rng.random()
            off = rng.randrange(0, 4096)
            if op < 0.55:
                data = bytes(rng.randrange(256) for _ in range(rng.randrange(1, 300)))
                sf.write(off, data)
                if off + len(data) > len(model):
                    model.extend(b"\x00" * (off + len(data) - len(model)))
                model[off:off + len(data)] = data
            elif op < 0.8:
                length = rng.randrange(1, 300)
                sf.punch_hole(off, length)
                if off + length > len(model):
                    model.extend(b"\x00" * (off + length - len(model)))
                model[off:off + length] = b"\x00" * length
            else:
                length = rng.randrange(1, 500)
                got = sf.read(off, length)
                want = bytes(model[off:off + length])
                self.assertEqual(got, want, f"step {step} off {off}")
        self.assertEqual(sf.read(0, sf.size), bytes(model))
        sf._layout.check_invariants()
        sf.close()

    def test_persistence_roundtrip(self):
        sf = SparseFile.create(self.path)
        sf.write(0, b"abc" * 1000)
        sf.punch_hole(500, 1000)
        sf.write(10_000, b"tail")
        want = sf.read(0, sf.size)
        sf.sync()
        sf.close()
        sf2 = SparseFile.open(self.path)
        self.assertEqual(sf2.read(0, sf2.size), want)
        self.assertEqual(sf2.verify(), [])
        sf2.close()

    def test_overwrite_whole_range(self):
        sf = SparseFile.create(self.path)
        sf.write(0, b"A" * 100)
        sf.write(0, b"B" * 100)
        self.assertEqual(sf.read(0, 100), b"B" * 100)
        sf.write(50, b"C" * 100)
        self.assertEqual(sf.read(0, 150), b"B" * 50 + b"C" * 100)
        sf.close()


if __name__ == "__main__":
    unittest.main()
