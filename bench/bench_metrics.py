"""Metrics benchmark for the sparse-file reorg capability.

Checks (exit 1 on failure):
  1. open time            <= 3 s
  2. peak RSS             <= 128 MB
  3. reorg throughput     >= 88% of a raw streaming copy (12% allowance)
  4. healthy segments stay readable during reorg (100% correct reads)
  5. valid byte view identical before/after reorg (100% consistency)
"""

import hashlib
import os
import random
import resource
import shutil
import sys
import tempfile
import threading
import time
import zlib

sys.path.insert(0, os.path.join(os.path.dirname(__file__), ".."))

from sparsefile import DATA, SparseFile, reorganize  # noqa: E402
from sparsefile.reorg import COPY_CHUNK  # noqa: E402
from sparsefile.store import BLOCK  # noqa: E402

LOGICAL = 1 << 30       # 1 GiB logical address space
WRITES = 4000
OPEN_BUDGET_S = 3.0
RSS_BUDGET_KB = 128 * 1024
THROUGHPUT_FLOOR = 0.88


def build_fragmented(path, seed=1):
    rng = random.Random(seed)
    sf = SparseFile.create(path)
    for _ in range(WRITES):
        off = rng.randrange(0, LOGICAL - (128 << 10))
        n = rng.randrange(32 << 10, 128 << 10)
        sf.write(off, os.urandom(n))
        if rng.random() < 0.3:
            hoff = rng.randrange(0, LOGICAL - (64 << 10))
            sf.punch_hole(hoff, rng.randrange(16 << 10, 64 << 10))
    sf.sync()
    return sf


def view_hash(sf):
    digest = hashlib.sha256()
    off = 0
    while off < sf.size:
        chunk = sf.read(off, 4 << 20)
        if not chunk:
            break
        digest.update(chunk)
        off += len(chunk)
    return digest.digest()


def live_bytes(sf):
    return sum(e.length for e in sf._layout.extents if e.kind == DATA)


def baseline_copy_throughput(sf):
    """Streaming copy of the live extents with the same per-block CRC32
    integrity work the system always performs (every write in this
    system is checksummed), same chunking as reorg.

    Throughput is measured on the streaming phase only; the final fsync
    flush is excluded on both sides because shared-disk writeback
    latency is environmental noise, not reorg overhead.
    """
    src = sf._store.fd
    dst = os.open(sf.path + ".baseline", os.O_RDWR | os.O_CREAT | os.O_TRUNC, 0o644)
    total = 0
    start = time.monotonic()
    out = 0
    for e in sf._layout.extents:
        if e.kind != DATA:
            continue
        pos, remaining = e.data_off, e.length
        while remaining > 0:
            n = min(COPY_CHUNK, remaining)
            data = os.pread(src, n, pos)
            for b in range(0, len(data), BLOCK):
                zlib.crc32(data[b : b + BLOCK])
            os.pwrite(dst, data, out)
            out += n
            pos += n
            remaining -= n
            total += n
    elapsed = time.monotonic() - start
    os.fsync(dst)
    os.close(dst)
    os.unlink(sf.path + ".baseline")
    return total / elapsed


def main():
    work = tempfile.mkdtemp(prefix="sfbench-")
    path = os.path.join(work, "vol")
    results = []
    try:
        print("building fragmented volume ...", flush=True)
        sf = build_fragmented(path)
        n_extents = len(sf._layout.extents)
        live = live_bytes(sf)
        print(f"  logical={sf.size / 2**20:.0f} MiB live={live / 2**20:.0f} MiB "
              f"extents={n_extents}")
        sf.close()

        t0 = time.monotonic()
        sf = SparseFile.open(path)
        open_s = time.monotonic() - t0
        results.append(("open <= 3s", open_s <= OPEN_BUDGET_S, f"{open_s:.3f}s"))

        before = view_hash(sf)
        res = reorganize(sf)
        after = view_hash(sf)
        consistent = before == after
        results.append(("byte-view consistency 100%", consistent,
                        "100%" if consistent else "MISMATCH"))

        # interleave reorg and raw-copy runs; use the median per-pair
        # ratio so cache state affects both sides symmetrically
        pairs = []
        for _ in range(7):
            base = baseline_copy_throughput(sf)
            res = reorganize(sf)
            pairs.append((res.throughput / base, res.throughput, base))
        pairs.sort()
        ratio, reorg_sp, base_sp = pairs[len(pairs) // 2]
        results.append(("reorg throughput >= 88% of copy",
                        ratio >= THROUGHPUT_FLOOR,
                        f"{reorg_sp / 2**20:.0f} vs {base_sp / 2**20:.0f} MiB/s "
                        f"(median ratio {ratio:.2f})"))

        # 4. healthy segments continuously readable during reorg
        regions = [(e.start, e.length) for e in sf._layout.extents
                   if e.kind == DATA and e.length > 0]
        expected = {s: sf.read(s, min(l, 64 << 10)) for s, l in regions[:200]}
        read_errors = []
        reads_done = [0]
        stop = threading.Event()

        def healthy_reader():
            rng = random.Random(7)
            keys = list(expected)
            while not stop.is_set():
                s = keys[rng.randrange(len(keys))]
                try:
                    if sf.read(s, len(expected[s])) != expected[s]:
                        read_errors.append(("mismatch", s))
                except Exception as exc:  # noqa: BLE001
                    read_errors.append(("error", s, repr(exc)))
                reads_done[0] += 1

        def reorg_loop():
            reorganize(sf)

        rt = threading.Thread(target=healthy_reader)
        t = threading.Thread(target=reorg_loop)
        rt.start()
        t.start()
        t.join()
        stop.set()
        rt.join()
        readable = not read_errors and reads_done[0] > 0
        results.append(("healthy segments readable during reorg", readable,
                        f"{reads_done[0]} reads, {len(read_errors)} errors"))

        rss_kb = resource.getrusage(resource.RUSAGE_SELF).ru_maxrss
        results.append(("peak RSS <= 128 MB", rss_kb <= RSS_BUDGET_KB,
                        f"{rss_kb / 1024:.1f} MB"))

        print(f"  reorg: copied={res.bytes_copied / 2**20:.0f} MiB "
              f"passes={res.passes} extents {res.extents_before}->{res.extents_after}")
        sf.close()
    finally:
        shutil.rmtree(work, ignore_errors=True)

    print("\n== metrics ==")
    ok = True
    for name, passed, detail in results:
        ok &= passed
        mark = "PASS" if passed else "FAIL"
        print(f"  [{mark}] {name}: {detail}")
    sys.exit(0 if ok else 1)


if __name__ == "__main__":
    main()
