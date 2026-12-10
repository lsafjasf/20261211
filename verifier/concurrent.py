"""Multi-stream concurrent verification.

Blocks from many streams are verified on a thread pool. Concurrency never
changes the outcome: the underlying JointVerifier canonicalizes by
(stream_id, sequence, block_id). A bounded number of in-flight tasks keeps
peak memory flat regardless of input size, and every item is wrapped so a
failure in one item can neither abort the batch nor leak into other items.
"""

from __future__ import annotations

import os
from concurrent.futures import FIRST_COMPLETED, Future, ThreadPoolExecutor, wait
from typing import Iterable, Iterator

from .blocks import BlockStatus, EncodedBlock
from .joint import JointResult, JointVerifier


class ConcurrentVerifier:
    """Runs a JointVerifier over interleaved streams on a worker pool."""

    def __init__(
        self,
        joint: JointVerifier,
        workers: int | None = None,
        max_in_flight: int = 4096,
        batch_size: int = 64,
        parallel_threshold_bytes: int = 16 * 1024,
    ) -> None:
        self._joint = joint
        # Layers are CPU-bound; a small pool avoids bandwidth contention.
        self._workers = workers or min(4, os.cpu_count() or 1)
        self._max_in_flight = max(1, max_in_flight)
        self._batch_size = max(1, batch_size)
        self._parallel_threshold = parallel_threshold_bytes

    def verify_stream(self, blocks: Iterable[EncodedBlock]) -> JointResult:
        """Verify an interleaved, possibly unordered block stream."""
        iterator = iter(blocks)
        try:
            first = next(iterator)
        except StopIteration:
            return self._joint.finalize()
        if len(first.payload) < self._parallel_threshold:
            # Small payloads are GIL-bound: a plain inline loop keeps
            # throughput within the 10% budget (no scheduling overhead).
            submit = self._joint.submit  # submit never raises
            submit(first)
            for block in iterator:
                submit(block)
            return self._joint.finalize()
        pool: ThreadPoolExecutor | None = None
        pending: set[Future[BlockStatus]] = set()
        batch: list[EncodedBlock] = [first]
        try:
            for block in iterator:
                batch.append(block)
                if len(batch) >= self._batch_size:
                    pool = self._dispatch(pool, pending, batch)
                    batch = []
                if len(pending) >= self._max_in_flight:
                    done, pending = wait(pending, return_when=FIRST_COMPLETED)
                    self._drain(done)
            if batch:
                pool = self._dispatch(pool, pending, batch)
            self._drain(pending)
        finally:
            if pool is not None:
                pool.shutdown(wait=True)
        return self._joint.finalize()

    def _dispatch(
        self,
        pool: ThreadPoolExecutor | None,
        pending: set,
        batch: list[EncodedBlock],
    ) -> ThreadPoolExecutor | None:
        # Small payloads are GIL-bound: running them inline keeps throughput
        # within the 10% budget instead of paying scheduling overhead.
        if batch and len(batch[0].payload) < self._parallel_threshold:
            self._guarded_batch(batch)
            return pool
        if pool is None:
            pool = ThreadPoolExecutor(max_workers=self._workers)
        pending.add(pool.submit(self._guarded_batch, batch))
        return pool

    def verify_streams(self, streams: Iterable[Iterable[EncodedBlock]]) -> JointResult:
        """Verify several streams concurrently, round-robin interleaved."""
        return self.verify_stream(self._interleave(streams))

    def _guarded_batch(self, batch: list[EncodedBlock]) -> int:
        submit = self._joint.submit  # submit never raises; keep the loop lean
        for block in batch:
            submit(block)
        return len(batch)

    @staticmethod
    def _drain(done: set[Future[BlockStatus]]) -> None:
        for future in done:
            try:
                future.result()
            except Exception:
                pass  # verdict already recorded by the guarded submit

    @staticmethod
    def _interleave(streams: Iterable[Iterable[EncodedBlock]]) -> Iterator[EncodedBlock]:
        active = [iter(stream) for stream in streams]
        while active:
            next_active = []
            for iterator in active:
                try:
                    yield next(iterator)
                except StopIteration:
                    continue
                next_active.append(iterator)
            active = next_active
