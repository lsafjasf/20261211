"""End-to-end demonstration of a per-namespace backend migration.

Run: python3 demo.py
"""

from __future__ import annotations

import threading
import time

from distlock import (
    DistributedLockManager,
    InMemoryLockBackend,
    MigrationCoordinator,
    NamespacePhase,
    SafetyAuditor,
)


def main() -> None:
    old = InMemoryLockBackend("redis-legacy")
    new = InMemoryLockBackend("etcd-replacement")
    manager = DistributedLockManager(old, new, prepare_ttl_cap=0.3)
    coordinator = MigrationCoordinator(
        manager,
        cutover_budget=5.0,
        prepare_seconds=0.2,
        retention_seconds=600.0,
    )

    namespace = "payments"
    resources = [(namespace, f"order-{i}") for i in range(4)]
    stop = threading.Event()

    def worker(worker_id: int) -> None:
        while not stop.is_set():
            for ns, resource in resources:
                if stop.is_set():
                    return
                lease = manager.acquire(
                    ns, resource, f"worker-{worker_id}", ttl=0.5, timeout=10
                )
                time.sleep(0.002)
                lease.release()

    threads = [threading.Thread(target=worker, args=(i,)) for i in range(6)]
    auditor = SafetyAuditor(manager, resources, interval=0.0005)
    auditor.start()
    for thread in threads:
        thread.start()

    time.sleep(0.2)
    print(f"phase before migration : {manager.phases.get(namespace).phase.value}")
    started = time.monotonic()
    result = coordinator.migrate(namespace)
    wall = time.monotonic() - started
    print(f"phase after migration  : {manager.phases.get(namespace).phase.value}")
    print(f"cutover window         : {result.cutover_seconds*1000:.1f} ms (budget 5000 ms)")
    print(f"migrate() wall time    : {wall*1000:.1f} ms")

    time.sleep(0.2)
    stop.set()
    for thread in threads:
        thread.join(timeout=5)
    report = auditor.stop()

    lease = manager.acquire(namespace, "post-cutover", "demo", ttl=2)
    print(f"post-cutover grant on  : {lease.backend_name}")
    lease.release()
    print(f"safety samples         : {report.samples}")
    print(f"dual-hold events       : {len(report.dual_hold_events)}")

    histogram = manager.metrics.acquire_wait
    print(
        "acquire wait p99       : "
        f"{histogram.percentile(99)*1000:.2f} ms (budget 100 ms, n={histogram.count})"
    )
    print(f"grants by backend      : {manager.metrics.grants_by_backend}")
    print(f"retention deadline at  : +{result.retention_until - result.drained_at:.0f}s")


if __name__ == "__main__":
    main()
