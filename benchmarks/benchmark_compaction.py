#!/usr/bin/env python3
"""Measure cancellation safety and the cost of cooperative checks."""

from __future__ import annotations

import json
import statistics
import sys
import tempfile
import threading
import time
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from lsmcompaction import (
    CancellationToken,
    JobState,
    LSMEngine,
    Record,
    evaluate_acceptance,
)
from lsmcompaction.merge import merge_records


def wait_until(predicate, timeout: float = 5.0) -> None:
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if predicate():
            return
        time.sleep(0.001)
    raise TimeoutError("benchmark condition did not become true")


def build_engine(directory: Path) -> tuple[LSMEngine, list]:
    engine = LSMEngine(
        directory,
        budget_bytes=100_000_000,
        max_concurrent_compactions=1,
        check_every=32,
    )
    tables = []
    payload = "p" * 96
    for table_index in range(8):
        rows = [
            Record(
                key=f"bench-{table_index:02d}-{index:07d}",
                value=payload,
                seq=table_index * 1_000_000 + index,
            )
            for index in range(12_000)
        ]
        tables.append(engine.flush(rows))
    return engine, tables


def merge_seconds(tables, check_every: int) -> float:
    token = CancellationToken()
    started = time.perf_counter()
    count = sum(
        1
        for _ in merge_records(
            tables,
            token,
            check_every=check_every,
        )
    )
    if count != 48_000:
        raise AssertionError(f"unexpected merged record count: {count}")
    return time.perf_counter() - started


def main() -> int:
    with tempfile.TemporaryDirectory() as temporary:
        engine, tables = build_engine(Path(temporary))
        expected = engine.items()
        errors: list[BaseException] = []
        stop = threading.Event()

        def reader() -> None:
            try:
                while not stop.is_set():
                    engine.get("bench-00-0000000")
                    if engine.items() != expected:
                        raise AssertionError("partial version observed")
            except BaseException as exc:
                errors.append(exc)

        readers = [threading.Thread(target=reader) for _ in range(4)]
        for thread in readers:
            thread.start()

        retiring = engine.start_compaction(
            [table.table_id for table in tables[:4]],
            token=CancellationToken(),
            check_every=8,
        )
        wait_until(
            lambda: retiring._writer is not None
            and retiring._writer.bytes_written > 0
        )
        successor = engine.start_compaction(
            [table.table_id for table in tables[4:]],
            check_every=64,
        )
        cancelled_at = time.monotonic()
        retiring.cancel("benchmark retirement")
        retired = retiring.wait(5)
        committed = successor.wait(5)
        successor_seconds = time.monotonic() - cancelled_at
        stop.set()
        for thread in readers:
            thread.join(5)

        if reader_errors := errors:
            raise reader_errors[0]
        if retired.status is not JobState.CANCELLED:
            raise AssertionError(f"retirement ended as {retired.status}")
        if committed.status is not JobState.COMMITTED:
            raise AssertionError(f"successor ended as {committed.status}")
        if engine.items() != expected:
            raise AssertionError("committed successor changed visible data")

        baseline = statistics.median(
            merge_seconds(tables[:4], 1_000_000) for _ in range(3)
        )
        checked = statistics.median(
            merge_seconds(tables[:4], 32) for _ in range(3)
        )
        throughput_ratio = baseline / checked
        disk_growth = max(
            0.0,
            committed.output_bytes / committed.input_bytes - 1.0,
        )
        residue = len(engine.audit_artifacts())
        metrics = engine.metrics_snapshot()
        acceptance = evaluate_acceptance(
            engine.acceptance_inputs(
                throughput_ratio=throughput_ratio,
                result=committed,
            )
        )
        report = {
            "measured": {
                "active_read_errors": metrics.read_errors,
                "resource_release_seconds": retired.release_seconds,
                "half_product_residue": residue,
                "throughput_ratio": round(throughput_ratio, 4),
                "disk_growth_ratio": round(disk_growth, 4),
                "successor_seconds": round(successor_seconds, 4),
                "reads": metrics.reads,
            },
            "acceptance": acceptance.as_dict(),
        }
        print(json.dumps(report, indent=2, sort_keys=True))
        return 0 if acceptance.passed else 1


if __name__ == "__main__":
    raise SystemExit(main())
