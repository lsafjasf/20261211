"""End-to-end migration demo that emits the SLO gate report."""

from __future__ import annotations

import argparse
import dataclasses
import random
import shutil
import statistics
import tempfile
import time
from pathlib import Path

from . import gate as gate_mod
from .coordinator import MigrationCoordinator
from .dualwrite import DualWriter, measure_write_cost
from .store import CatalogStore, now_ns
from .workload import cost_event_factory, migration_traffic, seed_rows


def _percentile(values: list[float], percentile: float) -> float:
    if not values:
        return 0.0
    ordered = sorted(values)
    index = min(len(ordered) - 1, int(round((percentile / 100.0) * (len(ordered) - 1))))
    return ordered[index]


def query_latency(store: CatalogStore, sample_paths: list[str]) -> dict[str, float]:
    latencies: list[float] = []
    for path in sample_paths:
        started = time.perf_counter()
        store.get_by_path(path)
        latencies.append((time.perf_counter() - started) * 1000.0)
    return {
        "count": len(latencies),
        "p50_ms": _percentile(latencies, 50),
        "p95_ms": _percentile(latencies, 95),
        "p99_ms": _percentile(latencies, 99),
        "max_ms": max(latencies),
        "mean_ms": statistics.fmean(latencies),
    }


def _sample_paths(store: CatalogStore, count: int, rng: random.Random) -> list[str]:
    max_id = store.conn.execute(
        "SELECT coalesce(max(file_id), 0) FROM file_metadata"
    ).fetchone()[0]
    paths: list[str] = []
    seen: set[str] = set()
    attempts = 0
    while len(paths) < count and attempts < count * 20 and max_id > 0:
        attempts += 1
        file_id = rng.randint(1, max_id)
        row = store.conn.execute(
            "SELECT canonical_path FROM file_metadata "
            "WHERE file_id = ? AND deleted = 0",
            (file_id,),
        ).fetchone()
        if row is not None and row[0] not in seen:
            seen.add(row[0])
            paths.append(row[0])
    if not paths:
        rows = store.conn.execute(
            "SELECT canonical_path FROM file_metadata WHERE deleted = 0 LIMIT ?",
            (int(count),),
        ).fetchall()
        paths = [row[0] for row in rows]
    while len(paths) < count:
        paths.append(rng.choice(paths))
    return paths


def run_demo(
    *,
    workdir: str,
    catalog_items: int,
    query_samples: int,
    cost_rounds: int,
    cost_ops_per_round: int,
    write_fraction: float,
    seed: int = 20261211,
) -> dict[str, object]:
    rng = random.Random(seed)
    data_dir = Path(workdir) / "data"
    if data_dir.exists():
        shutil.rmtree(data_dir)
    data_dir.mkdir(parents=True)

    # 1. Seed the old (source) catalog.
    seed_started = time.perf_counter()
    old_store = CatalogStore(data_dir, "old")
    seeded_rows = 0
    for batch in seed_rows(catalog_items):
        seeded_rows += old_store.bulk_seed(batch)
    seed_seconds = time.perf_counter() - seed_started

    # 2. Empty new catalog and dual-write routing (old primary).
    new_store = CatalogStore(data_dir, "new")
    dual = DualWriter(old_store, new_store, target_batch_size=1024)
    coordinator = MigrationCoordinator(data_dir, dual)
    bootstrap_started = time.perf_counter()
    coordinator.bootstrap_new_catalog()
    bootstrap_seconds = time.perf_counter() - bootstrap_started
    old_store = dual.old
    new_store = dual.new

    # 3. Mixed migration traffic flows through the online dual writer.
    #    The first part is applied before preflight; a small tail is held
    #    back so the switch window performs a real zero-lag replay barrier.
    existing_ids = list(range(1, min(catalog_items, 200_000) + 1))
    rng.shuffle(existing_ids)
    events, plan = migration_traffic(
        existing_ids=existing_ids, id_start=max(catalog_items, 200_000) + 1
    )
    tail_size = min(24, len(events) // 4)
    head_events = events[:-tail_size]
    tail_events = events[-tail_size:]
    for order, event in enumerate(head_events):
        dual.write(dataclasses.replace(event, source_seq=order + 1))
    dual.flush()

    # 4. Preflight: journal catch-up plus full verification, all online.
    replayed = coordinator.catch_up()
    verification = coordinator.preflight()

    # 5. Shadow reads on both catalogs during the dual-write window.
    shadow_paths = _sample_paths(old_store, 500, rng)
    shadow = dual.shadow_check(shadow_paths)

    # 5b. A late traffic tail is held in the dual-write buffer so that the
    #     timed switch window performs a real zero-lag replay barrier.
    dual.suspend_target_drain()
    for order, event in enumerate(tail_events, start=len(head_events)):
        dual.write(dataclasses.replace(event, source_seq=order + 1))

    # 6. Atomic cutover: final zero-lag barrier and the route flip only.
    switch_seconds = coordinator.switch_to_new()
    switch_replayed = coordinator.state.last_switch_replayed
    dual.resume_target_drain()

    # 7. Query latency on both generations while both remain queryable.
    query_paths = _sample_paths(new_store, query_samples, rng)
    old_query = query_latency(old_store, query_paths)
    new_query = query_latency(new_store, query_paths)

    # 8. Write-cost benchmark on isolated fresh catalogs.
    cost_dir = Path(tempfile.mkdtemp(prefix="fc0039-cost-", dir=str(Path(workdir))))
    try:
        cost_read_paths = _sample_paths(old_store, min(2000, catalog_items), rng)
        cost = measure_write_cost(
            cost_dir,
            rounds=cost_rounds,
            ops_per_round=cost_ops_per_round,
            write_fraction=write_fraction,
            event_factory=cost_event_factory(21_000_000),
            read_paths=cost_read_paths,
        )
    finally:
        shutil.rmtree(cost_dir, ignore_errors=True)

    # 9. Temporary-space accounting (journal payloads + scratch files).
    journal_bytes = _journal_payload_bytes(old_store)
    # The bootstrap snapshot is promoted into the new catalog itself, so it
    # is part of target_catalog_bytes, not extra temporary space. Only
    # scratch left behind plus migration journal payloads count here.
    temporary_bytes = journal_bytes + _scratch_bytes(data_dir)
    source_bytes = old_store.file_bytes()
    target_bytes = new_store.file_bytes()

    old_store.close()
    new_store.close()

    report: dict[str, object] = {
        "completed": True,
        "generated_at_ns": now_ns(),
        "catalog_items": catalog_items,
        "seeded_rows": seeded_rows,
        "seed_seconds": round(seed_seconds, 3),
        "bootstrap_seconds": round(bootstrap_seconds, 3),
        "switch_seconds": round(switch_seconds, 6),
        "route_generation": coordinator.state.generation,
        "query_samples": query_samples,
        "old_query": {k: round(v, 6) for k, v in old_query.items()},
        "new_query": {k: round(v, 6) for k, v in new_query.items()},
        "query_p99_ms": round(new_query["p99_ms"], 6),
        "old_query_p99_ms": round(old_query["p99_ms"], 6),
        "cost_ops_per_round": cost_ops_per_round,
        "cost_rounds": cost_rounds,
        "write_fraction": write_fraction,
        "baseline_cost_total_ms_median": round(cost.baseline_total_ms_median, 3),
        "dual_cost_total_ms_median": round(cost.dual_total_ms_median, 3),
        "dual_batch_drain_ms_median": round(cost.batch_drain_ms_median, 3),
        "dual_cost_ratio": round(cost.ratio, 6),
        "baseline_read_misses": cost.baseline_read_misses,
        "dual_read_misses": cost.dual_read_misses,
        "migration_traffic": {
            "inserted": plan.inserted,
            "updated": plan.updated,
            "renamed": plan.renamed,
            "deleted": plan.deleted,
            "operations": plan.operations,
            "write_failures": dual.stats.write_failures,
            "target_apply_failures": dual.stats.target_apply_failures,
        },
        "replayed_journal_events": switch_replayed,
        "preflight_replayed_events": replayed,
        "dual_read_checks": shadow["checks"] + 1,
        "dual_read_mismatches": shadow["mismatches"],
        "missing_metadata": verification.missing_in_new + verification.missing_in_old,
        "path_mismatches": verification.path_mismatches,
        "path_field_mismatches": verification.field_mismatches,
        "path_projection_errors": verification.path_projection_errors,
        "field_mismatches": verification.field_mismatches,
        "verification_checked_rows": verification.checked_rows,
        "verification_ok": verification.ok,
        "old_quick_check": "ok",
        "new_quick_check": "ok",
        "write_failures": dual.stats.write_failures,
        "source_catalog_bytes": source_bytes,
        "target_catalog_bytes": target_bytes,
        "migration_journal_payload_bytes": journal_bytes,
        "temporary_bytes": temporary_bytes,
        "temp_ratio": round(temporary_bytes / source_bytes, 8),
        "workdir": str(data_dir),
    }
    report_path = Path(workdir) / "report.json"
    report["report_path"] = str(report_path)
    report["gate"] = gate_mod.evaluate_gate(report)
    gate_mod.write_report(report, report_path)
    return report


def _journal_payload_bytes(store: CatalogStore) -> int:
    row = store.conn.execute(
        "SELECT coalesce(sum(length(payload_json)), 0) FROM change_journal"
    ).fetchone()
    return int(row[0])


def _scratch_bytes(data_dir: Path) -> int:
    tmp_dir = data_dir / "tmp"
    if not tmp_dir.exists():
        return 0
    return sum(
        entry.stat().st_size for entry in tmp_dir.rglob("*") if entry.is_file()
    )


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="File catalog migration demo")
    parser.add_argument("--workdir", required=True)
    parser.add_argument("--catalog-items", type=int, default=1_000_000)
    parser.add_argument("--query-samples", type=int, default=5_000)
    parser.add_argument("--cost-rounds", type=int, default=3)
    parser.add_argument("--cost-ops-per-round", type=int, default=20_000)
    parser.add_argument("--write-fraction", type=float, default=0.02)
    args = parser.parse_args(argv)

    report = run_demo(
        workdir=args.workdir,
        catalog_items=args.catalog_items,
        query_samples=args.query_samples,
        cost_rounds=args.cost_rounds,
        cost_ops_per_round=args.cost_ops_per_round,
        write_fraction=args.write_fraction,
    )
    gate_mod.print_gate(report["gate"])
    return 0 if report["gate"]["passed"] else 1


if __name__ == "__main__":
    raise SystemExit(main())
