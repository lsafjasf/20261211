import hashlib
import os
import random
import threading
import unittest

from sparsefile import SparseFile, reorganize
from sparsefile.store import BLOCK
from tests.test_sparse_file import SparseFileCase


def _view_hash(sf):
    digest = hashlib.sha256()
    off = 0
    while off < sf.size:
        chunk = sf.read(off, 1 << 16)
        if not chunk:
            break
        digest.update(chunk)
        off += len(chunk)
    return digest.hexdigest()


class TestReorg(SparseFileCase):
    def _fragmented(self, seed=7, extents=300):
        rng = random.Random(seed)
        sf = SparseFile.create(self.path)
        model = bytearray()
        for _ in range(extents):
            off = rng.randrange(0, 64 * 1024)
            if rng.random() < 0.7:
                data = os.urandom(rng.randrange(1, 2048))
                sf.write(off, data)
                if off + len(data) > len(model):
                    model.extend(b"\x00" * (off + len(data) - len(model)))
                model[off:off + len(data)] = data
            else:
                length = rng.randrange(1, 2048)
                sf.punch_hole(off, length)
                if off + length > len(model):
                    model.extend(b"\x00" * (off + length - len(model)))
                model[off:off + length] = b"\x00" * length
        return sf, bytes(model)

    def test_reorg_preserves_byte_view(self):
        sf, model = self._fragmented()
        before = _view_hash(sf)
        res = reorganize(sf)
        self.assertEqual(_view_hash(sf), before)
        self.assertEqual(sf.read(0, sf.size), model)
        self.assertEqual(sf.verify(), [])
        self.assertLessEqual(res.extents_after, res.extents_before)
        sf._layout.check_invariants()
        live = sum(e.length for e in sf._layout.extents if e.kind == 1)
        self.assertLessEqual(os.path.getsize(self.path + ".data"),
                             live + BLOCK * (res.extents_after + 1))
        sf.close()

    def test_reorg_survives_reopen(self):
        sf, model = self._fragmented(seed=9)
        reorganize(sf)
        sf.sync()
        sf.close()
        sf2 = SparseFile.open(self.path)
        self.assertEqual(sf2.read(0, sf2.size), model)
        self.assertEqual(sf2.verify(), [])
        sf2.close()

    def test_concurrent_replacement_is_atomic(self):
        """Overlapping writes: final view equals replay of completions."""
        sf = SparseFile.create(self.path)
        sf.write(0, b"\x00" * 8192)
        log = []
        log_lock = threading.Lock()

        def worker(tid):
            rng = random.Random(tid)
            for _ in range(40):
                off = rng.randrange(0, 6000)
                data = bytes([tid]) * rng.randrange(500, 3000)
                sf.write(off, data)
                with log_lock:
                    log.append((off, data))

        threads = [threading.Thread(target=worker, args=(t,)) for t in range(1, 9)]
        for t in threads:
            t.start()
        for t in threads:
            t.join()
        model = bytearray(8192)
        for off, data in log:
            model[off:off + len(data)] = data
        self.assertEqual(sf.read(0, sf.size), bytes(model))
        sf._layout.check_invariants()
        sf.close()

    def test_healthy_segments_readable_during_reorg(self):
        """Reads of healthy segments never fail nor change during reorg."""
        sf, model = self._fragmented(seed=11, extents=400)
        errors = []
        stop = threading.Event()

        def reader(tid):
            rng = random.Random(1000 + tid)
            while not stop.is_set():
                off = rng.randrange(0, max(1, len(model) - 512))
                length = rng.randrange(1, 512)
                try:
                    got = sf.read(off, length)
                    if got != model[off:off + length]:
                        errors.append(("mismatch", tid, off))
                except Exception as exc:  # noqa: BLE001
                    errors.append(("error", tid, repr(exc)))

        readers = [threading.Thread(target=reader, args=(t,)) for t in range(4)]
        for t in readers:
            t.start()
        reorganize(sf)
        stop.set()
        for t in readers:
            t.join()
        self.assertEqual(errors, [])
        self.assertEqual(sf.read(0, sf.size), model)
        sf.close()

    def test_reorg_with_concurrent_writes(self):
        """Writes racing the reorg must all survive in the final view."""
        sf, model = self._fragmented(seed=13, extents=200)
        model = bytearray(model)
        done = threading.Event()
        log = []
        log_lock = threading.Lock()

        def writer(tid):
            rng = random.Random(2000 + tid)
            while not done.is_set():
                off = rng.randrange(0, 64 * 1024)
                data = os.urandom(rng.randrange(1, 1024))
                sf.write(off, data)
                with log_lock:
                    log.append((off, data))

        writers = [threading.Thread(target=writer, args=(t,)) for t in range(3)]
        for t in writers:
            t.start()
        res = reorganize(sf)
        done.set()
        for t in writers:
            t.join()
        for off, data in log:
            if off + len(data) > len(model):
                model.extend(b"\x00" * (off + len(data) - len(model)))
            model[off:off + len(data)] = data
        self.assertEqual(sf.read(0, sf.size), bytes(model))
        self.assertGreaterEqual(res.passes, 1)
        sf._layout.check_invariants()
        sf.close()


if __name__ == "__main__":
    unittest.main()
