from __future__ import annotations

import argparse
import hashlib
import json
import os
import resource
import shutil
import tempfile
import threading
import time
from dataclasses import asdict
from datetime import datetime, timezone
from pathlib import Path

from .benchmark import (
    BenchmarkConfig,
    build_snapshot,
    base_key,
    generate_wal,
    run_contended_queries,
    run_queries,
    table_digest,
)
from .engine import Replica, TableDiff
from .format import DELETE, PUT, SnapshotMismatch, load_snapshot, open_wal


class TempTracker:
    def __init__(self, path: Path) -> None:
        self.path = path
        self.path.mkdir(parents=True, exist_ok=True)
        self.peak_bytes = 0

    def save_checkpoint(self, *, snapshot_id: str, applied_seq: int, offset: int) -> None:
        target = self.path / "resume-checkpoint.json"
        temporary = self.path / ".resume-checkpoint.json.tmp"
        payload = json.dumps(
            {
                "snapshot_id": snapshot_id,
                "applied_seq": applied_seq,
                "wal_offset": offset,
            },
            separators=(",", ":"),
        ).encode()
        temporary.write_bytes(payload)
        os.replace(temporary, target)
        size = sum(item.stat().st_size for item in self.path.iterdir())
        self.peak_bytes = max(self.peak_bytes, size)


def _prepare_workdir(requested: str | None) -> tuple[Path, bool]:
    if requested:
        path = Path(requested).resolve()
        path.mkdir(parents=True, exist_ok=True)
        return path, False
    root = Path.cwd() / ".work"
    root.mkdir(parents=True, exist_ok=True)
    return Path(tempfile.mkdtemp(prefix="replcatchup-", dir=root)), True


def _primary_apply(primary: dict[bytes, bytes], events) -> None:
    expected = None
    for event in events:
        if expected is None:
            expected = event.seq
        if event.seq != expected:
            raise RuntimeError("primary event sequence is not contiguous")
        expected += 1
        if event.op == PUT:
            assert event.value is not None
            primary[event.key] = event.value
        elif event.op == DELETE:
            primary.pop(event.key, None)
        else:
            raise RuntimeError("unsupported event operation")


def _diff_dict(diff: TableDiff) -> dict:
    result = asdict(diff)
    result["identical"] = diff.identical
    return result


def _sha256_file(path: Path) -> str:
    digest = hashlib.sha256()
    with path.open("rb") as stream:
        while chunk := stream.read(1024 * 1024):
            digest.update(chunk)
    return digest.hexdigest()


def run_benchmark(
    config: BenchmarkConfig,
    *,
    workdir: str | None = None,
    output: str | Path | None = None,
) -> dict:
    scenario_started = time.perf_counter()
    run_path, created_temp_root = _prepare_workdir(workdir)
    snapshot_path = run_path / "snapshot.bin"
    wal_path = run_path / "delta.wal"
    temp_tracker = TempTracker(run_path / "catchup-tmp")
    try:
        snapshot_started = time.perf_counter()
        snapshot = build_snapshot(snapshot_path, config)
        snapshot_build_seconds = time.perf_counter() - snapshot_started

        wal_started = time.perf_counter()
        wal_info, history = generate_wal(wal_path, config, snapshot)
        wal_build_seconds = time.perf_counter() - wal_started

        load_started = time.perf_counter()
        base_rows, loaded_snapshot = load_snapshot(snapshot_path)
        snapshot_load_seconds = time.perf_counter() - load_started
        if loaded_snapshot.sha256 != snapshot.sha256:
            raise RuntimeError("snapshot changed while loading")

        replica = Replica.from_snapshot(base_rows, loaded_snapshot)
        primary = dict(base_rows)
        wal = open_wal(
            wal_path,
            expected_snapshot_id=replica.snapshot_id,
            expected_snapshot_sha256=replica.snapshot_sha256,
            expected_base_seq=replica.snapshot_base_seq,
        )
        pin_guard = True
        try:
            open_wal(wal_path, expected_snapshot_id="different-snapshot")
        except SnapshotMismatch:
            pass
        else:
            pin_guard = False
        try:
            open_wal(wal_path, expected_snapshot_sha256="0" * 64)
        except SnapshotMismatch:
            pass
        else:
            pin_guard = False

        checkpoints = [
            {"seq": replica.snapshot_base_seq, "phase": "snapshot", "match": True}
        ]
        divergences: list[dict] = []

        def on_frame(frame, current: Replica) -> None:
            _primary_apply(primary, frame.events)
            view = current.pin()
            diff = TableDiff.compare(primary, view.rows)
            match = view.seq == frame.last_seq and diff.identical
            checkpoints.append(
                {
                    "seq": frame.last_seq,
                    "phase": "delta",
                    "events": len(frame.events),
                    "match": match,
                }
            )
            if not match:
                divergences.append(
                    {"seq": frame.last_seq, "diff": _diff_dict(diff)}
                )
            temp_tracker.save_checkpoint(
                snapshot_id=current.snapshot_id,
                applied_seq=view.seq,
                offset=frame.offset_end,
            )

        catch_errors: list[BaseException] = []
        catch_reports: list = []

        def catch_worker() -> None:
            try:
                catch_reports.append(replica.catch_up(wal, on_frame=on_frame))
            except BaseException as exc:
                catch_errors.append(exc)

        catch_thread = threading.Thread(target=catch_worker, daemon=True)
        catch_started = time.perf_counter()
        catch_thread.start()

        hot_keys = [
            base_key(index)
            for index in range(min(config.hot_pool_size, config.initial_keys))
        ]
        query_stats, query_mismatches, min_view_seq, max_view_seq = run_queries(
            replica,
            hot_keys=hot_keys,
            base_rows=base_rows,
            history=history,
            query_count=config.query_count,
            query_threads=config.query_threads,
            seed=config.seed + 1,
        )
        catch_thread.join()
        if catch_errors:
            raise RuntimeError(f"catch-up failed: {catch_errors[0]!r}") from catch_errors[0]
        incremental_catchup_seconds = time.perf_counter() - catch_started
        catch_report = catch_reports[0]
        end_to_end_seconds = snapshot_load_seconds + incremental_catchup_seconds

        final_view = replica.pin()
        final_diff = TableDiff.compare(primary, final_view.rows)
        final_digest_before = table_digest(final_view.rows)

        second_replica = Replica.from_snapshot(base_rows, loaded_snapshot)
        second_started = time.perf_counter()
        second_report = second_replica.catch_up(
            open_wal(
                wal_path,
                expected_snapshot_id=second_replica.snapshot_id,
                expected_snapshot_sha256=second_replica.snapshot_sha256,
                expected_base_seq=second_replica.snapshot_base_seq,
            )
        )
        second_elapsed = time.perf_counter() - second_started
        second_diff = TableDiff.compare(final_view.rows, second_replica.pin().rows)

        redelivered = next(wal.iter_frames(include_redelivery=True))
        redelivery_apply = replica.apply_frame(redelivered.events)
        final_digest_after = table_digest(replica.pin().rows)

        contended_stats = run_contended_queries(
            replica,
            hot_keys=hot_keys,
            readers=config.contended_readers,
            reads_per_thread=config.contended_reads_per_thread,
            seed=config.seed + 2,
        )

        bandwidth_ratio = catch_report.wire_bytes / loaded_snapshot.file_size
        temp_disk_ratio = temp_tracker.peak_bytes / loaded_snapshot.file_size
        continuity_ok = all(item["match"] for item in checkpoints)
        max_rss_mb = resource.getrusage(resource.RUSAGE_SELF).ru_maxrss / 1024
        total_seconds = time.perf_counter() - scenario_started

        gates = {
            "same_snapshot_pinned": pin_guard,
            "result_continuity": continuity_ok and query_mismatches == 0,
            "duplicate_keys_zero": final_diff.duplicate_keys == 0,
            "stale_value_hits_zero": final_diff.stale_value_hits == 0
            and query_mismatches == 0,
            "million_key_scale": config.initial_keys >= 1_000_000,
            "catchup_within_15min": end_to_end_seconds <= 900.0,
            "query_p99_le_100ms": query_stats.p99_ms <= 100.0,
            "bandwidth_le_50pct_baseline": bandwidth_ratio <= 0.5,
            "temp_disk_le_15pct": temp_disk_ratio <= 0.15,
        }
        failures = [name for name, passed in gates.items() if not passed]
        metrics = {
            "same_snapshot": pin_guard,
            "continuity_ok": continuity_ok,
            "duplicate_key_count": final_diff.duplicate_keys,
            "stale_value_hits": final_diff.stale_value_hits,
            "query_result_mismatches": query_mismatches,
            "table_divergences": len(divergences),
            "missing_in_replica": final_diff.missing_in_replica,
            "extra_in_replica": final_diff.extra_in_replica,
            "initial_key_count": config.initial_keys,
            "final_live_key_count": len(final_view),
            "mutation_event_count": wal_info.event_count,
            "catchup_frames": catch_report.frames,
            "catchup_events_applied": catch_report.events_applied,
            "duplicate_events_skipped": catch_report.duplicate_events_skipped,
            "redelivery_skipped_events": redelivery_apply.skipped_duplicates,
            "redelivery_digest_unchanged": final_digest_before == final_digest_after,
            "second_replica_catchup_seconds": second_elapsed,
            "second_replica_matches": second_diff.identical,
            "snapshot_load_seconds": snapshot_load_seconds,
            "incremental_catchup_seconds": incremental_catchup_seconds,
            "end_to_end_catchup_seconds": end_to_end_seconds,
            "snapshot_build_seconds": snapshot_build_seconds,
            "wal_build_seconds": wal_build_seconds,
            "query_count": query_stats.count,
            "query_threads": config.query_threads,
            "query_p50_ms": query_stats.p50_ms,
            "query_p95_ms": query_stats.p95_ms,
            "query_p99_ms": query_stats.p99_ms,
            "query_p999_ms": query_stats.p999_ms,
            "query_max_ms": query_stats.max_ms,
            "query_mean_ms": query_stats.mean_ms,
            "query_qps": query_stats.qps,
            "query_min_view_seq": min_view_seq,
            "query_max_view_seq": max_view_seq,
            "contended_read_samples": contended_stats.count,
            "contended_p99_ms": contended_stats.p99_ms,
            "bandwidth_baseline_bytes": loaded_snapshot.file_size,
            "bandwidth_incremental_bytes": catch_report.wire_bytes,
            "bandwidth_ratio": bandwidth_ratio,
            "snapshot_file_bytes": loaded_snapshot.file_size,
            "temp_peak_bytes": temp_tracker.peak_bytes,
            "temp_disk_ratio": temp_disk_ratio,
            "max_rss_mb": max_rss_mb,
            "total_scenario_seconds": total_seconds,
        }
        result = {
            "config": {
                **asdict(config),
                "workdir": workdir,
            },
            "metrics": metrics,
            "details": {
                "workdir": str(run_path),
                "snapshot": {
                    "snapshot_id": loaded_snapshot.snapshot_id,
                    "base_seq": loaded_snapshot.base_seq,
                    "key_count": loaded_snapshot.key_count,
                    "sha256": loaded_snapshot.sha256,
                    "file_name": snapshot_path.name,
                    "codec": "rcsnap/1",
                },
                "wal": {
                    "file_name": wal_path.name,
                    "frames": wal_info.frame_count,
                    "events": wal_info.event_count,
                    "sha256": _sha256_file(wal_path),
                    "codec": "rcwal/1+deflate",
                },
                "checkpoints": checkpoints,
                "table_diff": _diff_dict(final_diff),
                "divergences": divergences[:20],
                "query_latency": {
                    **asdict(query_stats),
                    "p50_ms": query_stats.p50_ms,
                    "p95_ms": query_stats.p95_ms,
                    "p99_ms": query_stats.p99_ms,
                    "p999_ms": query_stats.p999_ms,
                    "max_ms": query_stats.max_ms,
                    "mean_ms": query_stats.mean_ms,
                },
                "contended_latency": asdict(contended_stats),
                "redelivery": {
                    "skipped_duplicates": redelivery_apply.skipped_duplicates,
                    "digest_unchanged": final_digest_before == final_digest_after,
                },
                "second_replica": {
                    "frames": second_report.frames,
                    "events": second_report.events_received,
                    "applied_events": second_report.events_applied,
                    "skipped_duplicates": second_report.duplicate_events_skipped,
                    "wire_bytes": second_report.wire_bytes,
                    "start_seq": second_report.start_seq,
                    "end_seq": second_report.end_seq,
                    "elapsed_seconds": second_elapsed,
                    "matches": second_diff.identical,
                },
            },
            "gates": {
                "passed": not failures,
                "gates": gates,
                "failures": failures,
                "thresholds": {
                    "catchup_deadline_seconds": 900.0,
                    "query_p99_max_ms": 100.0,
                    "bandwidth_ratio_max": 0.5,
                    "temp_disk_ratio_max": 0.15,
                    "min_initial_keys": 1_000_000,
                },
            },
        }
        report = {
            "generated_at_utc": datetime.now(timezone.utc).isoformat(),
            "task": "read-only replica snapshot-anchored incremental catch-up",
            "result": result,
            "verdict": {
                "passed": not failures,
                "gates": gates,
                "failures": failures,
                "thresholds": result["gates"]["thresholds"],
            },
        }
        if output is not None:
            output_path = Path(output)
            output_path.parent.mkdir(parents=True, exist_ok=True)
            output_path.write_text(
                json.dumps(report, indent=2, ensure_ascii=False) + "\n",
                encoding="utf-8",
            )
        return report
    finally:
        if (
            created_temp_root or (config.cleanup_workdir and workdir is None)
        ) and run_path.exists():
            shutil.rmtree(run_path, ignore_errors=True)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Run replica catch-up acceptance benchmark")
    parser.add_argument("--output", default="artifacts/replica-catchup-report.json")
    parser.add_argument("--workdir", default=None)
    parser.add_argument("--keep-workdir", action="store_true")
    args = parser.parse_args(argv)
    config = BenchmarkConfig(
        cleanup_workdir=not args.keep_workdir and args.workdir is None
    )
    report = run_benchmark(config, workdir=args.workdir, output=args.output)
    gates = report["verdict"]["gates"]
    print(json.dumps({"passed": report["verdict"]["passed"], "gates": gates}, indent=2))
    return 0 if report["verdict"]["passed"] else 1


if __name__ == "__main__":
    raise SystemExit(main())
