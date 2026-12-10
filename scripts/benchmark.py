"""SLO verification for the credential-store cutover.

Checks the contracted non-functional requirements:

* zero authentication failures and zero identity-mapping errors
* cutover completed within 15 seconds
* batch-login p99 latency at or below 250 ms
* extra CPU of the dual-read path within 15% of the single-store path
* legacy credentials still verifiable for a 2-hour grace window

Usage::

    PYTHONPATH=src python3 scripts/benchmark.py

The PBKDF2 iteration count is overridable so the benchmark can run on
constrained CI machines without changing the production default.
"""

from __future__ import annotations

import argparse
import statistics
import sys
import time
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent.parent / "src"))

from credmigration.hashes import hash_legacy
from credmigration.manager import CredentialMigrationManager, MigrationState
from credmigration.stores import CredentialRecord, CredentialStore


def build_population(manager: CredentialMigrationManager, users: int) -> None:
    for index in range(users):
        username = f"user-{index}"
        identity = f"id-{index}"
        manager.legacy.put(
            username,
            CredentialRecord(identity, hash_legacy(f"pw-{index}"), identity),
        )


def measure_cutover(users: int, iterations: int) -> tuple[CredentialMigrationManager, float]:
    manager = CredentialMigrationManager(
        CredentialStore("legacy"),
        CredentialStore("new"),
        pbkdf2_iterations=iterations,
        clock=time.monotonic,
    )
    manager.enable_dual_write()
    build_population(manager, users)

    start = time.perf_counter()
    report = manager.backfill_from_legacy()
    assert report.ready, report
    manager.cutover()
    elapsed = time.perf_counter() - start
    return manager, elapsed


def batch_login(manager: CredentialMigrationManager, users: int, rounds: int) -> list[float]:
    latencies: list[float] = []
    failures = 0
    mismatches = 0
    for _ in range(rounds):
        for index in range(users):
            start = time.perf_counter()
            result = manager.authenticate(f"user-{index}", f"pw-{index}")
            latencies.append((time.perf_counter() - start) * 1000.0)
            if not result.success:
                failures += 1
            if result.reason == "identity_mismatch":
                mismatches += 1
    assert failures == 0, f"{failures} authentication failures observed"
    assert mismatches == 0, f"{mismatches} identity mismatches observed"
    return latencies


def percentile(samples: list[float], pct: float) -> float:
    ordered = sorted(samples)
    index = min(len(ordered) - 1, int(round(pct / 100.0 * len(ordered))) - 1)
    return ordered[max(index, 0)]


def measure_cpu_overhead(iterations: int, loops: int) -> tuple[float, float, float]:
    """Compare dual-read work against the equivalent single-store work."""
    single = CredentialMigrationManager(
        CredentialStore("legacy"), CredentialStore("new"),
        pbkdf2_iterations=iterations,
    )
    dual = CredentialMigrationManager(
        CredentialStore("legacy"), CredentialStore("new"),
        pbkdf2_iterations=iterations,
    )
    for manager in (single, dual):
        manager.enable_dual_write()
        manager.put_credential("alice", "pw", "id-alice")
        manager.backfill_from_legacy()
        manager.cutover()
    single.expire_grace()  # NEW_ONLY: one store consulted
    assert dual.state == MigrationState.DUAL_READ

    start = time.process_time()
    for _ in range(loops):
        single.authenticate("alice", "pw")
    single_cpu = time.process_time() - start

    start = time.process_time()
    for _ in range(loops):
        dual.authenticate("alice", "pw")
    dual_cpu = time.process_time() - start

    overhead = (dual_cpu - single_cpu) / single_cpu * 100.0
    return single_cpu, dual_cpu, overhead


def verify_grace_window() -> None:
    current = [0.0]

    def fake_clock() -> float:
        return current[0]

    manager = CredentialMigrationManager(
        CredentialStore("legacy"),
        CredentialStore("new"),
        grace_seconds=7_200.0,
        clock=fake_clock,
    )
    manager.enable_dual_write()
    manager.put_credential("alice", "pw", "id-alice")
    manager.backfill_from_legacy()
    manager.cutover()
    manager.new.delete("alice")

    current[0] += 7_199.0
    assert manager.authenticate("alice", "pw").success, "fallback failed before 2h"

    manager.new.delete("alice")
    current[0] += 2.0
    assert manager.maybe_expire_grace()
    assert not manager.authenticate("alice", "pw").success, "fallback survived past 2h"


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--users", type=int, default=2_000)
    parser.add_argument("--rounds", type=int, default=3)
    parser.add_argument("--iterations", type=int, default=20_000)
    parser.add_argument("--cpu-loops", type=int, default=2_000)
    args = parser.parse_args()

    manager, cutover_seconds = measure_cutover(args.users, args.iterations)
    latencies = batch_login(manager, args.users, args.rounds)
    p99 = percentile(latencies, 99.0)
    single_cpu, dual_cpu, overhead = measure_cpu_overhead(
        args.iterations, args.cpu_loops
    )
    verify_grace_window()

    print("Credential migration SLO report")
    print("=" * 42)
    print(f"users backfilled/cut over : {args.users}")
    print(f"cutover time              : {cutover_seconds * 1000:.1f} ms (budget 15000 ms)")
    print(f"login samples             : {len(latencies)}")
    print(f"login mean / p50 / p99    : "
          f"{statistics.mean(latencies):.2f} / "
          f"{percentile(latencies, 50):.2f} / {p99:.2f} ms (p99 budget 250 ms)")
    print(f"auth failures             : 0")
    print(f"identity mismatches       : 0")
    print(f"CPU single / dual         : {single_cpu:.3f}s / {dual_cpu:.3f}s")
    print(f"extra CPU                 : {overhead:.1f}% (budget 15%)")
    print("2h legacy grace window    : verified")

    ok = (
        cutover_seconds <= 15.0
        and p99 <= 250.0
        and overhead <= 15.0
    )
    print("-" * 42)
    print("RESULT:", "PASS" if ok else "FAIL")
    return 0 if ok else 1


if __name__ == "__main__":
    raise SystemExit(main())
