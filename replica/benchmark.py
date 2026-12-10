from __future__ import annotations

import bisect
import hashlib
import random
import struct
import threading
import time
from dataclasses import dataclass
from pathlib import Path
from typing import Iterator

from .engine import Replica, TableDiff
from .format import (
    DELETE,
    PUT,
    Event,
    SnapshotInfo,
    WalInfo,
    create_snapshot,
    write_wal,
)


@dataclass(frozen=True, slots=True)
class BenchmarkConfig:
    seed: int = 20261211
    initial_keys: int = 1_000_000
    value_size: int = 96
    update_events: int = 220_000
    churn_keys: int = 180_000
    delete_events: int = 10_000
    insert_events: int = 30_000
    batch_events: int = 8_192
    query_count: int = 200_000
    query_threads: int = 16
    hot_pool_size: int = 100_000
    contended_readers: int = 16
    contended_reads_per_thread: int = 40_000
    cleanup_workdir: bool = True

    @property
    def mutation_events(self) -> int:
        return self.update_events + self.delete_events + self.insert_events


@dataclass(frozen=True, slots=True)
class QueryStats:
    count: int
    p50_ms: float
    p95_ms: float
    p99_ms: float
    p999_ms: float
    max_ms: float
    mean_ms: float
    qps: float
    elapsed_seconds: float


@dataclass(frozen=True, slots=True)
class HotHistory:
    sequences: dict[bytes, list[int]]
    values: dict[bytes, list[bytes | None]]

    def expected(
        self, key: bytes, view_seq: int, base_value: bytes | None
    ) -> bytes | None:
        seqs = self.sequences.get(key)
        if not seqs:
            return base_value
        index = bisect.bisect_right(seqs, view_seq) - 1
        if index < 0:
            return base_value
        return self.values[key][index]


def base_key(index: int) -> bytes:
    return f"k{index:023d}".encode()


def inserted_key(index: int) -> bytes:
    return f"n{index:023d}".encode()


def make_value(sequence: int, token: int, size: int) -> bytes:
    seed = struct.pack("<QQ", sequence, token)
    first = hashlib.blake2b(seed, digest_size=32).digest()
    second = hashlib.sha256(seed + first).digest()
    third = hashlib.blake2b(seed + second, digest_size=32).digest()
    payload = struct.pack("<Q", sequence) + first + second + third
    return payload[:size]


def build_snapshot(path: Path, config: BenchmarkConfig) -> SnapshotInfo:
    records = (
        (base_key(index), make_value(index, index, config.value_size))
        for index in range(config.initial_keys)
    )
    return create_snapshot(
        path,
        records,
        snapshot_id="snap-0001",
        base_seq=config.initial_keys,
        key_count=config.initial_keys,
        value_size=config.value_size,
    )


def generate_wal(
    path: Path,
    config: BenchmarkConfig,
    snapshot: SnapshotInfo,
) -> tuple[WalInfo, HotHistory]:
    rng = random.Random(config.seed)
    hot_limit = min(config.hot_pool_size, config.initial_keys)
    sequences = {base_key(index): [] for index in range(hot_limit)}
    values = {base_key(index): [] for index in range(hot_limit)}
    state = {"sequence": snapshot.base_seq}

    def batch_source() -> Iterator[list[Event]]:
        batch: list[Event] = []

        def emit(op: int, key: bytes, value: bytes | None) -> None:
            nonlocal batch
            state["sequence"] += 1
            sequence = state["sequence"]
            batch.append(Event(seq=sequence, op=op, key=key, value=value))
            if key in sequences:
                sequences[key].append(sequence)
                values[key].append(value)
            if len(batch) == config.batch_events:
                yield batch
                batch = []

        update_pool = max(1, min(config.churn_keys, config.initial_keys))
        for _ in range(config.update_events):
            index = rng.randrange(update_pool)
            sequence = state["sequence"] + 1
            yield from emit(
                PUT,
                base_key(index),
                make_value(sequence, index, config.value_size),
            )
        delete_start = max(0, config.initial_keys - config.delete_events)
        for index in range(delete_start, config.initial_keys):
            yield from emit(DELETE, base_key(index), None)
        for index in range(config.insert_events):
            sequence = state["sequence"] + 1
            yield from emit(
                PUT,
                inserted_key(index),
                make_value(sequence, config.initial_keys + index, config.value_size),
            )
        if batch:
            yield batch

    info = write_wal(
        path,
        batch_source(),
        snapshot_id=snapshot.snapshot_id,
        snapshot_sha256=snapshot.sha256,
        base_seq=snapshot.base_seq,
    )
    if info.last_seq != snapshot.base_seq + config.mutation_events:
        raise RuntimeError("generated WAL sequence count mismatch")
    return info, HotHistory(sequences=sequences, values=values)


def table_digest(rows) -> str:
    digest = hashlib.sha256()
    for key in sorted(rows):
        value = rows[key]
        digest.update(struct.pack("<II", len(key), len(value)))
        digest.update(key)
        digest.update(value)
    return digest.hexdigest()


def summarize_latencies(samples_ns: list[int], elapsed_seconds: float) -> QueryStats:
    if not samples_ns:
        return QueryStats(0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, 0.0, elapsed_seconds)
    ordered = sorted(samples_ns)

    def percentile(fraction: float) -> float:
        index = min(len(ordered) - 1, max(0, int(fraction * len(ordered) + 0.999999) - 1))
        return ordered[index] / 1_000_000

    total = sum(ordered)
    return QueryStats(
        count=len(ordered),
        p50_ms=percentile(0.50),
        p95_ms=percentile(0.95),
        p99_ms=percentile(0.99),
        p999_ms=percentile(0.999),
        max_ms=ordered[-1] / 1_000_000,
        mean_ms=(total / len(ordered)) / 1_000_000,
        qps=len(ordered) / elapsed_seconds if elapsed_seconds else 0.0,
        elapsed_seconds=elapsed_seconds,
    )


def run_queries(
    replica: Replica,
    *,
    hot_keys: list[bytes],
    base_rows,
    history: HotHistory | None,
    query_count: int,
    query_threads: int,
    seed: int,
) -> tuple[QueryStats, int, int, int]:
    if query_count <= 0 or query_threads <= 0:
        return summarize_latencies([], 0.0), 0, replica.applied_seq, replica.applied_seq
    samples_by_thread: list[list[int]] = [[] for _ in range(query_threads)]
    mismatches = [0] * query_threads
    min_seq = [replica.applied_seq] * query_threads
    max_seq = [replica.applied_seq] * query_threads
    errors: list[BaseException] = []
    start_gate = threading.Event()
    barrier = threading.Barrier(query_threads + 1)

    def worker(worker_id: int) -> None:
        try:
            rng = random.Random(seed + worker_id)
            base = query_count // query_threads
            count = base + (1 if worker_id < query_count % query_threads else 0)
            local_samples = samples_by_thread[worker_id]
            barrier.wait()
            start_gate.wait()
            for _ in range(count):
                key = hot_keys[rng.randrange(len(hot_keys))]
                started = time.perf_counter_ns()
                result = replica.lookup(key)
                local_samples.append(time.perf_counter_ns() - started)
                if result.view_seq < min_seq[worker_id]:
                    min_seq[worker_id] = result.view_seq
                if result.view_seq > max_seq[worker_id]:
                    max_seq[worker_id] = result.view_seq
                if history is not None:
                    expected = history.expected(key, result.view_seq, base_rows[key])
                    if result.value != expected:
                        mismatches[worker_id] += 1
        except BaseException as exc:
            errors.append(exc)

    threads = [
        threading.Thread(target=worker, args=(index,), daemon=True)
        for index in range(query_threads)
    ]
    for thread in threads:
        thread.start()
    barrier.wait()
    started = time.perf_counter()
    start_gate.set()
    for thread in threads:
        thread.join()
    elapsed = time.perf_counter() - started
    if errors:
        raise RuntimeError(f"query worker failed: {errors[0]!r}")
    samples = [sample for group in samples_by_thread for sample in group]
    return (
        summarize_latencies(samples, elapsed),
        sum(mismatches),
        min(min_seq),
        max(max_seq),
    )


def run_contended_queries(
    replica: Replica,
    *,
    hot_keys: list[bytes],
    readers: int,
    reads_per_thread: int,
    seed: int,
) -> QueryStats:
    stats, _, _, _ = run_queries(
        replica,
        hot_keys=hot_keys,
        base_rows={},
        history=None,
        query_count=readers * reads_per_thread,
        query_threads=readers,
        seed=seed,
    )
    return stats
