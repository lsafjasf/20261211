#!/usr/bin/env python3
"""Repeatable acceptance gate for LSM summary corruption and rebuild SLOs."""

from __future__ import annotations

import argparse
import json
import tempfile
import threading
import time
from pathlib import Path

from lsmguard import EngineOptions, LSMEngine
from lsmguard.sstable import summary_path_for
from lsmguard.summary import FILE_HEADER

P99_LIMIT_MS = 120.0
CPU_LIMIT_FRACTION = 0.20
SPACE_LIMIT_RATIO = 0.15
MEMORY_LIMIT_MIB = 512.0


def _value(index: int) -> bytes:
    return f"value-{index:08d}-".encode() + b"x" * 40


def _key(index: int) -> bytes:
    return f"key-{index:08d}".encode()


def _query_indices(records: int, queries: int) -> list[int]:
    queries = max(1, min(queries, records))
    if queries == 1:
        return [0]
    return sorted({(index * (records - 1)) // (queries - 1) for index in range(queries)})


def _summary_slots(data_path: Path) -> dict[str, tuple[int, int]]:
    raw = summary_path_for(data_path).read_bytes()
    unpacked = FILE_HEADER.unpack(raw[: FILE_HEADER.size])
    return {"A": (unpacked[4], unpacked[5]), "B": (unpacked[7], unpacked[8])}


def _corrupt_copy(data_path: Path, copy: str) -> None:
    path = summary_path_for(data_path)
    raw = bytearray(path.read_bytes())
    offset, _length = _summary_slots(data_path)[copy]
    raw[offset + 16] ^= 0xA7
    path.write_bytes(raw)


def _rss_peak_mib() -> float:
    try:
        for line in Path("/proc/self/status").read_text().splitlines():
            if line.startswith("VmHWM:"):
                return int(line.split()[1]) / 1024.0
    except OSError:
        pass
    return 0.0


def _query_batch(
    engine: LSMEngine, indices: list[int]
) -> tuple[int, dict[str, object]]:
    missing = 0
    for index in indices:
        if engine.get(_key(index)) != _value(index):
            missing += 1
    return missing, engine.stats()


def _build(root: Path, records: int, block_size: int) -> None:
    options = EngineOptions(
        auto_repair=False,
        block_size=block_size,
        read_memory_limit=512 * 1024 * 1024,
    )
    engine = LSMEngine(root, options)
    engine.bulk_load((_key(index), _value(index)) for index in range(records))
    engine.close()


def _open(root: Path, block_size: int) -> LSMEngine:
    return LSMEngine(
        root,
        EngineOptions(
            auto_repair=False,
            block_size=block_size,
            read_memory_limit=512 * 1024 * 1024,
        ),
    )


def _scenario(stats: dict[str, object], missing: int) -> dict[str, object]:
    return {
        "false_negatives": missing,
        "p99_ms": stats["latency"]["p99_ms"],
        "p50_ms": stats["latency"]["p50_ms"],
        "healthy_summary_hit_rate": stats["healthy_summary_hit_rate"],
        "summary_positive_on_existing": stats["existing_summary_positive_rate"],
        "summary_route_rate": stats["summary_route_rate"],
        "counters": stats["counters"],
    }


def run(records: int, queries: int, block_size: int) -> dict[str, object]:
    indices = _query_indices(records, queries)
    with tempfile.TemporaryDirectory(prefix="lsmguard-slo-") as temp:
        root = Path(temp)
        _build(root, records, block_size)
        data_path = root / "sst-0000000000000001.sst"
        data_bytes = data_path.stat().st_size
        summary_bytes = summary_path_for(data_path).stat().st_size

        engine = _open(root, block_size)
        engine.reset_metrics()
        missing, stats = _query_batch(engine, indices)
        healthy = _scenario(stats, missing)
        healthy["table_status"] = stats["tables"][0]["summary_status"]
        engine.close()

        _corrupt_copy(data_path, "A")
        engine = _open(root, block_size)
        engine.reset_metrics()
        missing, stats = _query_batch(engine, indices)
        single_copy = _scenario(stats, missing)
        single_copy["table_status"] = stats["tables"][0]["summary_status"]
        single_copy["summary_copy"] = stats["tables"][0]["summary_copy"]
        engine.close()

        _corrupt_copy(data_path, "B")
        engine = _open(root, block_size)
        engine.reset_metrics()
        missing, stats = _query_batch(engine, indices)
        dual_copy = _scenario(stats, missing)
        dual_copy["table_status"] = stats["tables"][0]["summary_status"]

        rebuild_result: dict[str, object] = {}

        def rebuild_worker() -> None:
            try:
                rebuild_result["reports"] = engine.rebuild_all_summaries(
                    cpu_ratio=0.18
                )
            except BaseException as exc:
                rebuild_result["error"] = f"{type(exc).__name__}: {exc}"

        rebuild_thread = threading.Thread(
            target=rebuild_worker, name="slo-rebuild", daemon=True
        )
        engine.reset_metrics()
        rebuild_thread.start()
        cursor = 0
        rebuild_missing = 0
        sampled = 0
        while rebuild_thread.is_alive():
            index = indices[cursor % len(indices)]
            if engine.get(_key(index)) != _value(index):
                rebuild_missing += 1
            cursor += 1
            sampled += 1
        rebuild_thread.join(timeout=60.0)
        rebuild_stats = engine.stats()
        concurrent_rebuild = {
            "queries_during_rebuild": sampled,
            "false_negatives": rebuild_missing,
            "p99_ms": rebuild_stats["latency"]["p99_ms"],
            "p50_ms": rebuild_stats["latency"]["p50_ms"],
        }

        engine.reset_metrics()
        post_missing, post_stats = _query_batch(engine, indices)
        post_rebuild = _scenario(post_stats, post_missing)
        post_rebuild["table_status"] = post_stats["tables"][0]["summary_status"]

        final_stats = engine.stats()
        read_peak_bytes = final_stats["read_memory"]["peak_bytes"]
        read_limit_bytes = final_stats["read_memory"]["limit_bytes"]
        process_rss_peak_mib = _rss_peak_mib()
        reports = rebuild_result.get("reports", [])
        rebuild_report = reports[0] if reports else {}
        rebuild_cpu = float(rebuild_report.get("cpu_fraction", 1.0))
        summary_after = summary_path_for(data_path).stat().st_size
        space_ratio = summary_after / data_bytes
        engine.close()

    all_false_negatives = (
        healthy["false_negatives"]
        + single_copy["false_negatives"]
        + dual_copy["false_negatives"]
        + concurrent_rebuild["false_negatives"]
        + post_rebuild["false_negatives"]
    )
    p99_values = {
        "healthy": healthy["p99_ms"],
        "single_copy_corrupt": single_copy["p99_ms"],
        "dual_copy_corrupt": dual_copy["p99_ms"],
        "during_rebuild": concurrent_rebuild["p99_ms"],
        "post_rebuild": post_rebuild["p99_ms"],
    }
    gates = {
        "zero_false_negatives": all_false_negatives == 0,
        "healthy_summary_hit_rate_100pct": (
            healthy["healthy_summary_hit_rate"] == 1.0
            and healthy["summary_positive_on_existing"] == 1.0
            and post_rebuild["healthy_summary_hit_rate"] == 1.0
        ),
        "query_p99_within_120ms": all(
            value <= P99_LIMIT_MS for value in p99_values.values()
        ),
        "rebuild_cpu_within_20pct": rebuild_cpu <= CPU_LIMIT_FRACTION,
        "summary_space_within_15pct": space_ratio <= SPACE_LIMIT_RATIO,
        "read_memory_within_512mib": (
            read_peak_bytes <= read_limit_bytes <= 512 * 1024 * 1024
            and process_rss_peak_mib <= MEMORY_LIMIT_MIB
        ),
    }
    passed = bool(
        rebuild_report.get("status") == "healthy"
        and "error" not in rebuild_result
        and all(gates.values())
    )
    return {
        "generated_at": time.strftime("%Y-%m-%dT%H:%M:%S%z"),
        "config": {
            "records": records,
            "queries_per_scenario": len(indices),
            "block_size": block_size,
            "bits_per_key": 8,
            "repair_cpu_ratio": 0.18,
        },
        "thresholds": {
            "false_negatives": 0,
            "healthy_summary_hit_rate": 1.0,
            "p99_ms": P99_LIMIT_MS,
            "rebuild_cpu_fraction": CPU_LIMIT_FRACTION,
            "summary_space_ratio": SPACE_LIMIT_RATIO,
            "read_memory_bytes": 512 * 1024 * 1024,
        },
        "storage": {
            "data_bytes": data_bytes,
            "summary_bytes_initial": summary_bytes,
            "summary_bytes_rebuilt": summary_after,
            "summary_space_ratio": space_ratio,
        },
        "scenarios": {
            "healthy": healthy,
            "single_copy_corrupt": single_copy,
            "dual_copy_corrupt": dual_copy,
            "during_rebuild": concurrent_rebuild,
            "post_rebuild": post_rebuild,
        },
        "rebuild": {
            "status": rebuild_report.get("status"),
            "elapsed_ms": rebuild_report.get("elapsed_ms"),
            "cpu_fraction": rebuild_cpu,
            "error": rebuild_result.get("error"),
        },
        "read_memory": {
            "engine_peak_bytes": read_peak_bytes,
            "engine_limit_bytes": read_limit_bytes,
            "process_rss_peak_mib": process_rss_peak_mib,
        },
        "gates": gates,
        "passed": passed,
    }


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--records", type=int, default=50_000)
    parser.add_argument("--queries", type=int, default=3_000)
    parser.add_argument("--block-size", type=int, default=64 * 1024)
    parser.add_argument(
        "--artifact",
        type=Path,
        default=Path("artifacts/lsm-summary-slo.json"),
    )
    args = parser.parse_args()
    report = run(args.records, args.queries, args.block_size)
    args.artifact.parent.mkdir(parents=True, exist_ok=True)
    args.artifact.write_text(
        json.dumps(report, indent=2, sort_keys=True) + "\n", encoding="utf-8"
    )
    print(json.dumps(report["gates"], indent=2, sort_keys=True))
    print(
        "p99_ms="
        + json.dumps(
            {
                name: round(float(value), 3)
                for name, value in {
                    "healthy": report["scenarios"]["healthy"]["p99_ms"],
                    "single_copy": report["scenarios"]["single_copy_corrupt"][
                        "p99_ms"
                    ],
                    "dual_copy": report["scenarios"]["dual_copy_corrupt"]["p99_ms"],
                    "during_rebuild": report["scenarios"]["during_rebuild"]["p99_ms"],
                }.items()
            },
            sort_keys=True,
        )
    )
    print(
        f"rebuild_cpu={report['rebuild']['cpu_fraction']:.3f} "
        f"summary_space={report['storage']['summary_space_ratio']:.3f} "
        f"read_peak_mib={report['read_memory']['engine_peak_bytes'] / 1048576:.2f} "
        f"rss_peak_mib={report['read_memory']['process_rss_peak_mib']:.2f}"
    )
    print(f"artifact={args.artifact}")
    return 0 if report["passed"] else 1


if __name__ == "__main__":
    raise SystemExit(main())
