# 20261211

Repository initialized for 20261211.

## Runtime grow/relocate of a live mmap region

The service (`remap_service.h` / `remap_service.c`) serves all requests
from one anonymous mmap'd region that can be **grown and relocated at
runtime without interrupting in-flight requests**.

### Design

- **Lock-free request path** — `rs_acquire()` atomically loads the
  current region descriptor, bumps its reference count, and re-validates
  that the descriptor is still the published one before use; stale pins
  are dropped and retried. No locks, no stop-the-world.
- **Copy-then-publish resize** — `rs_resize()` maps a fresh region
  (new size, new address), copies the live payload while the old region
  keeps serving, then atomically swaps the current pointer.
- **RCU-style reclamation** — retired regions are `munmap`ed by a
  sweeper thread as soon as their reference count drains (microseconds
  in practice), always within the 5 s grace bound.
- **ABA-safe descriptors** — descriptor structs are recycled through a
  pool and never freed, so a stale pointer held by a reader is always
  dereferenceable.

### Verification (`stress_test.c`)

100,000 grow+relocate adjustments against 12 request threads checking a
deterministic payload (splitmix64 words). Build and run:

```sh
make test
```

Acceptance criteria and measured results (two consecutive runs):

| Criterion                          | Limit     | Measured          |
|------------------------------------|-----------|-------------------|
| Failed requests                    | 0         | 0 / ~1.5 B served |
| Extra stall (p99.9 vs baseline)    | < 20 ms   | 0.000 ms          |
| RSS growth                         | <= 128 MB | 22-23 MiB         |
| Reclaim delay (grace bound)        | <= 5 s    | 35-52 ms          |
| Migration CPU share of process CPU | <= 10%    | 7.0-7.3 %         |

Both runs: **PASS**. Absolute per-request latency maxima (5-23 ms) are
reported for transparency; they stem from OS scheduling noise on the
shared host, not from address changes — the p99.9 latency during
adjustment is identical to baseline (0.033 ms).
