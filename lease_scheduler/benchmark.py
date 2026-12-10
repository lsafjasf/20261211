from __future__ import annotations

import json
import platform
import tempfile
import threading
import time
from pathlib import Path

from .engine import LeaseScheduler
from .ledger import LeaseLedger
from .models import TaskLease, TaskSpec
from .resources import CpuPeakMonitor, cpu_affinity_limit


def run_benchmark(
    *,
    task_count: int = 10_000,
    cluster_count: int = 2,
    batch_size: int = 512,
    timeout_seconds: float = 600.0,
    max_cpus: int = 2,
) -> dict[str, object]:
    if task_count < 1:
        raise ValueError("task_count must be positive")
    if not 1 <= cluster_count <= 4:
        raise ValueError("cluster_count must be within 1..4")

    with tempfile.TemporaryDirectory(prefix="lease-benchmark-") as tempdir:
        with cpu_affinity_limit(max_cpus) as allowed_cpus:
            return _run_in_directory(
                Path(tempdir),
                task_count=task_count,
                cluster_count=cluster_count,
                batch_size=batch_size,
                timeout_seconds=timeout_seconds,
                max_cpus=max_cpus,
                allowed_cpus=allowed_cpus,
            )


def _run_in_directory(
    directory: Path,
    *,
    task_count: int,
    cluster_count: int,
    batch_size: int,
    timeout_seconds: float,
    max_cpus: int,
    allowed_cpus: int,
) -> dict[str, object]:
    ledger = LeaseLedger(directory / "leases.db")
    scheduled_at = time.time() + 0.25
    specs = [
        TaskSpec(
            task_id=f"task-{index:06d}",
            window_start=scheduled_at,
            window_end=scheduled_at + timeout_seconds,
            idempotency_key=f"migration-{index:06d}",
            payload=f"payload-{index}",
        )
        for index in range(task_count)
    ]
    accepted = ledger.submit_many(specs, now=time.time())
    if accepted != task_count:
        raise RuntimeError(f"benchmark setup accepted {accepted}/{task_count} tasks")

    delivered: list[list[TaskLease]] = [[] for _ in range(cluster_count)]
    barrier = threading.Barrier(cluster_count)
    termination = time.monotonic() + timeout_seconds

    def make_sink(index: int):
        def sink(lease: TaskLease) -> None:
            delivered[index].append(lease)

        return sink

    schedulers = [
        LeaseScheduler(
            directory / "leases.db",
            cluster_id=f"cluster-{index}",
            sink=make_sink(index),
            batch_size=batch_size,
            ledger=ledger,
        )
        for index in range(cluster_count)
    ]

    def drain_cluster(scheduler: LeaseScheduler) -> None:
        barrier.wait()
        while time.monotonic() < termination:
            outcome = scheduler.dispatch_once()
            if outcome.leases:
                continue
            if ledger.count_ready(now=time.time()) == 0:
                return
            time.sleep(0.01)

    workers = [
        threading.Thread(
            target=drain_cluster,
            args=(scheduler,),
            name=scheduler.config.cluster_id,
        )
        for scheduler in schedulers
    ]
    monitor = CpuPeakMonitor()
    for worker in workers:
        worker.start()
    monitor.start()
    for worker in workers:
        worker.join(timeout=max(0.0, termination - time.monotonic() + 5.0))
    cpu_peak = monitor.stop()
    ledger.expire_missed(now=time.time())
    stats = ledger.stats()

    all_leases = [lease for leases in delivered for lease in leases]
    keys = [lease.idempotency_key for lease in all_leases]
    duplicate_dispatches = len(keys) - len(set(keys))
    max_lateness = max((lease.lateness_seconds for lease in all_leases), default=0.0)
    dispatched_at = [lease.dispatched_at for lease in all_leases if lease.dispatched_at]
    last_dispatch = max(dispatched_at, default=scheduled_at)
    clear_seconds = max(0.0, last_dispatch - scheduled_at)
    live_threads = sum(worker.is_alive() for worker in workers)

    criteria = {
        "cross_cluster_duplicate_dispatches": {
            "observed": duplicate_dispatches,
            "limit": 0,
            "pass": duplicate_dispatches == 0,
        },
        "missed_window_rate": {
            "observed": stats.missed_rate,
            "limit": 0.0001,
            "pass": stats.missed_rate < 0.0001,
        },
        "backlog_clear_seconds": {
            "observed": clear_seconds,
            "limit": timeout_seconds,
            "pass": stats.dispatched == task_count and clear_seconds <= timeout_seconds,
        },
        "max_lateness_seconds": {
            "observed": max_lateness,
            "limit": 2.0,
            "pass": max_lateness <= 2.0,
        },
        "cpu_peak_cores": {
            "observed": cpu_peak,
            "limit": float(max_cpus),
            "pass": cpu_peak <= float(max_cpus),
        },
    }
    return {
        "timestamp_utc": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        "environment": {
            "python": platform.python_version(),
            "platform": platform.platform(),
            "allowed_cpus": allowed_cpus,
        },
        "workload": {
            "tasks": task_count,
            "clusters": cluster_count,
            "batch_size": batch_size,
            "window_seconds": timeout_seconds,
        },
        "summary": {
            "overall_pass": all(item["pass"] for item in criteria.values()),
            "accepted_tasks": accepted,
            "dispatched_tasks": stats.dispatched,
            "ready_tasks": stats.ready,
            "missed_tasks": stats.missed,
            "duplicate_claims": stats.duplicate_claims,
            "clusters_used": list(stats.clusters),
            "throughput_tasks_per_second": (
                stats.dispatched / clear_seconds if clear_seconds > 0 else 0.0
            ),
            "live_workers": live_threads,
        },
        "criteria": criteria,
    }


def write_report(report: dict[str, object], path: str | Path) -> None:
    destination = Path(path)
    destination.parent.mkdir(parents=True, exist_ok=True)
    destination.write_text(
        json.dumps(report, ensure_ascii=False, indent=2) + "\n",
        encoding="utf-8",
    )
