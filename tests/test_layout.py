import random
import unittest

from sparsefile.layout import DATA, HOLE, Extent, ExtentMap


class TestExtentMap(unittest.TestCase):
    def test_replace_splits_overlapping_extents(self):
        m = ExtentMap()
        m.replace(0, 100, DATA, 0)
        m.replace(40, 60, DATA, 1000)
        kinds = [(e.start, e.end, e.kind) for e in m.extents]
        self.assertEqual(kinds, [(0, 40, DATA), (40, 60, DATA), (60, 100, DATA)])
        self.assertEqual(m.extents[2].data_off, 60)
        m.check_invariants()

    def test_adjacent_holes_always_merge(self):
        m = ExtentMap()
        m.replace(0, 100, DATA, 0)
        m.replace(10, 20, HOLE)
        m.replace(30, 40, HOLE)
        m.replace(15, 35, HOLE)
        holes = [e for e in m.extents if e.kind == HOLE]
        self.assertEqual(len(holes), 1)
        self.assertEqual((holes[0].start, holes[0].end), (10, 40))
        m.check_invariants()

    def test_replace_extends_file_with_hole(self):
        m = ExtentMap()
        m.replace(0, 10, DATA, 0)
        m.replace(50, 60, DATA, 10)
        self.assertEqual(m.size, 60)
        self.assertEqual([(e.start, e.end, e.kind) for e in m.extents],
                         [(0, 10, DATA), (10, 50, HOLE), (50, 60, DATA)])
        m.check_invariants()

    def test_random_ops_keep_invariants(self):
        rng = random.Random(42)
        m = ExtentMap()
        for _ in range(3000):
            start = rng.randrange(0, 500)
            end = start + rng.randrange(1, 80)
            kind = rng.choice([DATA, HOLE])
            m.replace(start, end, kind, rng.randrange(0, 1 << 20))
            m.check_invariants()

    def test_iter_range_clips(self):
        m = ExtentMap()
        m.replace(0, 10, DATA, 0)
        m.replace(20, 30, DATA, 10)
        got = [(cs, ce) for _, cs, ce in m.iter_range(5, 25)]
        self.assertEqual(got, [(5, 10), (10, 20), (20, 25)])


if __name__ == "__main__":
    unittest.main()
