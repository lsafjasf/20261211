import os
import random
import unittest

from sparsefile import DATA, SparseFile, reorganize
from sparsefile.store import BLOCK
from tests.test_sparse_file import SparseFileCase


class TestErrorLocalization(SparseFileCase):
    def _build(self, seed):
        rng = random.Random(seed)
        sf = SparseFile.create(self.path)
        off = 0
        for _ in range(12):
            off += rng.randrange(0, 3) * BLOCK  # holes between segments
            blocks = rng.randrange(1, 6)
            sf.write(off, os.urandom(blocks * BLOCK))
            off += blocks * BLOCK
        return sf

    def test_localization_precision_and_recall(self):
        """Corrupted blocks are reported exactly: 100% precision/recall."""
        for seed in range(5):
            sf = self._build(seed)
            extents = [e for e in sf._layout.extents if e.kind == DATA]
            rng = random.Random(100 + seed)
            targets = []
            for e in extents:
                for b in range(-(-e.length // BLOCK)):
                    if rng.random() < 0.35:
                        targets.append((e, b))
            fd = os.open(self.path + ".data", os.O_RDWR)
            for e, b in targets:
                os.pwrite(fd, b"\xAA" * BLOCK, e.data_off + b * BLOCK)
            os.close(fd)
            expected = []
            for e, b in sorted(targets, key=lambda t: (t[0].start, t[1])):
                s = e.start + b * BLOCK
                interval = (s, min(s + BLOCK, e.end))
                if expected and expected[-1][1] >= interval[0]:
                    expected[-1] = (expected[-1][0], interval[1])
                else:
                    expected.append(interval)
            self.assertEqual(sf.verify(), expected, f"seed {seed}")
            sf.close()

    def test_clean_file_reports_nothing(self):
        sf = self._build(seed=99)
        self.assertEqual(sf.verify(), [])
        sf.close()

    def test_verify_after_reorg_still_exact(self):
        sf = self._build(seed=5)
        reorganize(sf)
        extents = [e for e in sf._layout.extents if e.kind == DATA]
        e = extents[1]
        fd = os.open(self.path + ".data", os.O_RDWR)
        os.pwrite(fd, b"\xBB" * BLOCK, e.data_off)
        os.close(fd)
        self.assertEqual(sf.verify(), [(e.start, min(e.start + BLOCK, e.end))])
        sf.close()


if __name__ == "__main__":
    unittest.main()
