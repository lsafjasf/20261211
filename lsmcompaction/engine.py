"""LSM engine with cancellable, atomically published compactions."""

from __future__ import annotations

import math
import threading
import time
import uuid
from dataclasses import dataclass
from enum import Enum
from pathlib import Path
from typing import Any, Iterable

from .acceptance import AcceptanceInputs
from .budget import BudgetLease, BudgetTimeout, ResourceBudget
from .manifest import ManifestStore
from .merge import merge_records
from .metrics import Metrics, MetricsSnapshot
from .records import Record
from .sst import (
    DiskGrowthExceeded,
    SSTable,
    SSTWriter,
    write_sstable,
)
from .token import CancellationToken, CompactionCancelled


class JobState(str, Enum):
    PENDING = "pending"
    RUNNING = "running"
    COMMITTING = "committing"
    COMMITTED = "committed"
    CANCELLED = "cancelled"
    FAILED = "failed"


class InputConflict(RuntimeError):
    """A compaction's input set changed before it could publish."""


@dataclass(frozen=True, slots=True)
class CompactionResult:
    job_id: str
    status: JobState
    input_ids: tuple[str, ...]
    input_bytes: int
    output_bytes: int
    output_table_id: str | None
    cleanup_seconds: float
    release_seconds: float
    error: str | None = None

    @property
    def committed(self) -> bool:
        return self.status is JobState.COMMITTED


@dataclass(frozen=True, slots=True)
class _Version:
    revision: int
    tables: tuple[SSTable, ...]


class CompactionJob:
    """Handle for one asynchronous compaction."""

    def __init__(
        self,
        engine: "LSMEngine",
        job_id: str,
        input_tables: tuple[SSTable, ...],
        target_level: int,
        token: CancellationToken,
        check_every: int,
        drop_tombstones: bool,
        input_version: _Version,
    ) -> None:
        self._engine = engine
        self.job_id = job_id
        self.input_tables = input_tables
        self.target_level = target_level
        self.token = token
        self.check_every = check_every
        self.drop_tombstones = drop_tombstones
        self._input_version = input_version
        self._state = JobState.PENDING
        self._done = threading.Event()
        self._result: CompactionResult | None = None
        self._thread: threading.Thread | None = None
        self._writer: SSTWriter | None = None
        self._lease: BudgetLease | None = None
        self._resources_released = False
        self._output_table: SSTable | None = None

    @property
    def input_ids(self) -> tuple[str, ...]:
        return tuple(table.table_id for table in self.input_tables)

    @property
    def input_bytes(self) -> int:
        return sum(table.size_bytes for table in self.input_tables)

    @property
    def state(self) -> JobState:
        with self._engine._lock:
            return self._state

    def cancel(self, reason: str = "requested") -> bool:
        """Request retirement unless publication has already started."""

        with self._engine._lock:
            if self._state in {
                JobState.COMMITTING,
                JobState.COMMITTED,
                JobState.CANCELLED,
                JobState.FAILED,
            }:
                return False
            return self.token.cancel(reason)

    def retire(self, timeout: float = 5.0) -> CompactionResult:
        """Cancel and wait for cleanup/resource release."""

        self.cancel("retired")
        return self.wait(timeout)

    def wait(self, timeout: float | None = None) -> CompactionResult:
        if not self._done.wait(timeout):
            raise TimeoutError(f"compaction {self.job_id} did not finish")
        if self._result is None:
            raise RuntimeError("compaction finished without a result")
        return self._result

    @property
    def done(self) -> bool:
        return self._done.is_set()

    def _set_state(self, state: JobState) -> None:
        with self._engine._lock:
            self._state = state


class LSMEngine:
    """A small LSM store whose compaction outputs publish atomically."""

    def __init__(
        self,
        directory: str | Path,
        *,
        budget_bytes: int = 512 * 1024 * 1024,
        max_concurrent_compactions: int = 2,
        max_levels: int = 4,
        check_every: int = 256,
    ) -> None:
        if max_levels <= 0:
            raise ValueError("max_levels must be positive")
        if check_every <= 0:
            raise ValueError("check_every must be positive")
        self.directory = Path(directory)
        self.directory.mkdir(parents=True, exist_ok=True)
        self.max_levels = max_levels
        self.check_every = check_every
        self.budget = ResourceBudget(budget_bytes, max_concurrent_compactions)
        self.metrics = Metrics()
        self._manifest = ManifestStore(self.directory)
        self._lock = threading.RLock()
        self._path_refs: dict[Path, int] = {}
        self._pending_deletes: set[Path] = set()
        self._active_inputs: set[str] = set()
        self._active_artifacts: set[Path] = set()
        self._jobs: dict[str, CompactionJob] = {}
        self._next_sequence = 1
        self._sequence_lock = threading.Lock()
        revision, tables, next_sequence = self._manifest.load()
        self._next_sequence = max(1, next_sequence)
        self._current = _Version(revision=revision, tables=tables)
        self._remove_orphan_tables()

    @property
    def current_revision(self) -> int:
        with self._lock:
            return self._current.revision

    @property
    def tables(self) -> tuple[SSTable, ...]:
        with self._lock:
            return self._current.tables

    def table_ids(self) -> tuple[str, ...]:
        return tuple(table.table_id for table in self.tables)

    def _remove_orphan_tables(self) -> None:
        referenced = {table.path.resolve() for table in self.tables}
        for path in self.directory.iterdir():
            is_stage = path.name.startswith(".") or path.name.endswith(".stage")
            is_orphan_sst = path.suffix == ".sst" and path.resolve() not in referenced
            if is_stage or is_orphan_sst:
                try:
                    path.unlink()
                except IsADirectoryError:
                    continue

    def _pin(self) -> _Version:
        with self._lock:
            version = self._current
            for table in version.tables:
                path = table.path.resolve()
                self._path_refs[path] = self._path_refs.get(path, 0) + 1
            return version

    def _unpin(self, version: _Version) -> None:
        cleanup: set[Path] = set()
        with self._lock:
            for table in version.tables:
                path = table.path.resolve()
                remaining = self._path_refs.get(path, 0) - 1
                if remaining <= 0:
                    self._path_refs.pop(path, None)
                    if path in self._pending_deletes:
                        self._pending_deletes.remove(path)
                        cleanup.add(path)
                else:
                    self._path_refs[path] = remaining
        self._safe_unlink(cleanup)

    def _safe_unlink(self, paths: Iterable[Path]) -> None:
        for path in paths:
            try:
                path.unlink(missing_ok=True)
            except OSError:
                pass

    def get(self, key: str, default: Any = None) -> Any:
        self.metrics.read_started()
        version = self._pin()
        try:
            newest: Record | None = None
            for table in version.tables:
                if not (table.min_key <= key <= table.max_key):
                    continue
                for record in table.iter_records():
                    if record.key != key:
                        continue
                    if newest is None or record.seq > newest.seq:
                        newest = record
            if newest is None or newest.deleted:
                return default
            return newest.value
        except BaseException:
            self.metrics.read_failed()
            raise
        finally:
            self._unpin(version)

    def items(self) -> dict[str, Any]:
        self.metrics.read_started()
        version = self._pin()
        try:
            newest: dict[str, Record] = {}
            for table in version.tables:
                for record in table.iter_records():
                    previous = newest.get(record.key)
                    if previous is None or record.seq > previous.seq:
                        newest[record.key] = record
            return {
                key: record.value
                for key, record in newest.items()
                if not record.deleted
            }
        except BaseException:
            self.metrics.read_failed()
            raise
        finally:
            self._unpin(version)

    def flush(self, records: Iterable[Record], *, level: int = 0) -> SSTable:
        """Atomically add a sorted, immutable table to the current version."""

        if not 0 <= level < self.max_levels:
            raise ValueError(f"level must be within [0, {self.max_levels})")
        ordered = sorted(records, key=lambda item: (item.key, -item.seq))
        if not ordered:
            raise ValueError("cannot flush an empty record set")
        with self._sequence_lock:
            self._next_sequence = max(
                self._next_sequence,
                max(record.seq for record in ordered) + 1,
            )
        table_id = f"flush-{uuid.uuid4().hex[:16]}"
        final_path = self.directory / f"{table_id}.sst"
        with self._lock:
            self._active_artifacts.add(final_path)
        try:
            table = write_sstable(
                self.directory,
                table_id,
                ordered,
                level=level,
            )
            with self._lock:
                cleanup = self._publish_locked((table,), set())
        except BaseException:
            self._safe_unlink((final_path,))
            raise
        finally:
            with self._lock:
                self._active_artifacts.discard(final_path)
        self._safe_unlink(cleanup)
        return table

    def flush_pairs(
        self, pairs: Iterable[tuple[str, Any]], *, level: int = 0
    ) -> SSTable:
        with self._sequence_lock:
            start = self._next_sequence
            rows = list(pairs)
            self._next_sequence += len(rows)
        records = [
            Record(key=str(key), value=value, seq=start + index)
            for index, (key, value) in enumerate(rows)
        ]
        return self.flush(records, level=level)

    def next_sequence(self) -> int:
        with self._sequence_lock:
            sequence = self._next_sequence
            self._next_sequence += 1
            return sequence

    def _publish_locked(
        self,
        added: tuple[SSTable, ...],
        removed_ids: set[str],
    ) -> set[Path]:
        old = self._current
        kept = [
            table
            for table in old.tables
            if table.table_id not in removed_ids
        ]
        combined = tuple(
            sorted(
                kept + list(added),
                key=lambda table: (table.level, table.min_key, table.table_id),
            )
        )
        with self._sequence_lock:
            next_sequence = self._next_sequence
        self._manifest.save(old.revision + 1, combined, next_sequence)
        new_version = _Version(revision=old.revision + 1, tables=combined)
        self._current = new_version

        live_paths = {table.path.resolve() for table in combined}
        stale = {
            table.path.resolve()
            for table in old.tables
            if table.table_id in removed_ids
            and table.path.resolve() not in live_paths
        }
        if not stale:
            return set()
        cleanup = {path for path in stale if self._path_refs.get(path, 0) == 0}
        self._pending_deletes.update(stale - cleanup)
        return cleanup

    def audit_artifacts(self) -> list[Path]:
        """Return staged or unreferenced files that are not live artifacts."""

        with self._lock:
            referenced = {
                table.path.resolve() for table in self._current.tables
            }
            active = {
                path.resolve() for path in self._active_artifacts
            }
            pending = set(self._pending_deletes)
        orphans: list[Path] = []
        for path in self.directory.iterdir():
            resolved = path.resolve()
            if (
                path.name == "MANIFEST.json"
                or resolved in active
                or resolved in pending
            ):
                continue
            is_stage = path.name.startswith(".") or path.name.endswith(".stage")
            is_orphan_sst = (
                path.suffix == ".sst" and resolved not in referenced
            )
            if is_stage or is_orphan_sst:
                orphans.append(path)
        return sorted(orphans)

    def start_compaction(
        self,
        input_ids: Iterable[str],
        *,
        target_level: int | None = None,
        token: CancellationToken | None = None,
        check_every: int | None = None,
        drop_tombstones: bool | None = None,
    ) -> CompactionJob:
        requested_ids = tuple(dict.fromkeys(input_ids))
        if len(requested_ids) < 2:
            raise ValueError("compaction requires at least two input tables")
        cancellation = token or CancellationToken()
        batch = self.check_every if check_every is None else check_every
        if batch <= 0:
            raise ValueError("check_every must be positive")

        with self._lock:
            version = self._current
            by_id = {table.table_id: table for table in version.tables}
            missing = [table_id for table_id in requested_ids if table_id not in by_id]
            if missing:
                raise KeyError(f"unknown input tables: {', '.join(missing)}")
            overlap = self._active_inputs.intersection(requested_ids)
            if overlap:
                raise InputConflict(
                    f"tables already claimed: {', '.join(sorted(overlap))}"
                )
            inputs = tuple(by_id[table_id] for table_id in requested_ids)
            highest = max(table.level for table in inputs)
            selected_target = (
                min(self.max_levels - 1, highest + 1)
                if target_level is None
                else target_level
            )
            if not 0 <= selected_target < self.max_levels:
                raise ValueError(
                    f"target_level must be within [0, {self.max_levels})"
                )
            input_set = set(requested_ids)
            outside = [
                table for table in version.tables if table.table_id not in input_set
            ]
            bottommost = not any(
                table.level > selected_target for table in outside
            )
            drop = bottommost if drop_tombstones is None else drop_tombstones

            self._active_inputs.update(requested_ids)
            for table in version.tables:
                path = table.path.resolve()
                self._path_refs[path] = self._path_refs.get(path, 0) + 1
            job_id = f"compact-{uuid.uuid4().hex[:12]}"
            job = CompactionJob(
                engine=self,
                job_id=job_id,
                input_tables=inputs,
                target_level=selected_target,
                token=cancellation,
                check_every=batch,
                drop_tombstones=drop,
                input_version=version,
            )
            self._jobs[job_id] = job
            self.metrics.compaction_started()

        try:
            thread = threading.Thread(
                target=self._run_job,
                args=(job,),
                name=f"lsm-{job_id}",
                daemon=True,
            )
            job._thread = thread
            thread.start()
        except BaseException:
            self._release_job_resources(job)
            raise
        return job

    def compact(
        self,
        input_ids: Iterable[str],
        *,
        target_level: int | None = None,
        token: CancellationToken | None = None,
        timeout: float | None = None,
    ) -> CompactionResult:
        job = self.start_compaction(
            input_ids,
            target_level=target_level,
            token=token,
        )
        return job.wait(timeout)

    def _run_job(self, job: CompactionJob) -> None:
        job._set_state(JobState.RUNNING)
        writer: SSTWriter | None = None
        lease: BudgetLease | None = None
        output: SSTable | None = None
        status = JobState.FAILED
        error: str | None = None
        cleanup_seconds = 0.0
        final_output_bytes = 0

        try:
            lease = self.budget.acquire(
                job.input_bytes,
                token=job.token,
            )
            job._lease = lease
            output_id = f"compact-{uuid.uuid4().hex[:16]}"
            final_path = self.directory / f"{output_id}.sst"
            max_output = max(1, math.ceil(job.input_bytes * 1.10))
            writer = SSTWriter(
                final_path=final_path,
                table_id=output_id,
                level=job.target_level,
                max_bytes=max_output,
            )
            job._writer = writer
            with self._lock:
                self._active_artifacts.update(
                    {writer.stage_path, writer.final_path}
                )

            for record in merge_records(
                job.input_tables,
                job.token,
                check_every=job.check_every,
                drop_tombstones=job.drop_tombstones,
            ):
                writer.append(record)
            job.token.throw_if_cancelled()
            writer.seal()
            job.token.throw_if_cancelled()

            output = self._commit_job(job, writer)
            status = JobState.COMMITTED
            if output is not None:
                final_output_bytes = output.size_bytes
                job._output_table = output
        except CompactionCancelled as exc:
            status = JobState.CANCELLED
            error = str(exc)
        except BudgetTimeout as exc:
            if job.token.is_cancelled:
                status = JobState.CANCELLED
            else:
                status = JobState.FAILED
            error = str(exc)
        except InputConflict as exc:
            status = JobState.FAILED
            error = str(exc)
        except DiskGrowthExceeded as exc:
            status = JobState.FAILED
            error = str(exc)
        except BaseException as exc:
            status = JobState.FAILED
            error = f"{type(exc).__name__}: {exc}"
        finally:
            cancel_at = job.token.requested_at
            cleanup_started = time.monotonic()
            if writer is not None and not writer.published:
                writer.abort()
            cleanup_seconds = max(0.0, time.monotonic() - cleanup_started)
            if lease is not None:
                lease.release()
                self._release_job_resources(job)
            else:
                self._release_job_resources(job)
            release_seconds = 0.0
            if cancel_at is not None:
                release_seconds = max(
                    0.0, time.monotonic() - cancel_at
                )

            with self._lock:
                job._state = status
                if writer is not None:
                    self._active_artifacts.discard(writer.stage_path)
                    self._active_artifacts.discard(writer.final_path)
            self.metrics.compaction_finished(
                status.value,
                input_bytes=job.input_bytes,
                output_bytes=final_output_bytes,
                cleanup_seconds=cleanup_seconds,
                release_seconds=release_seconds,
            )
            job._result = CompactionResult(
                job_id=job.job_id,
                status=status,
                input_ids=job.input_ids,
                input_bytes=job.input_bytes,
                output_bytes=final_output_bytes,
                output_table_id=(
                    output.table_id if output is not None else None
                ),
                cleanup_seconds=cleanup_seconds,
                release_seconds=release_seconds,
                error=error,
            )
            job._done.set()

    def _commit_job(
        self, job: CompactionJob, writer: SSTWriter
    ) -> SSTable | None:
        with self._lock:
            if job.token.is_cancelled:
                job.token.throw_if_cancelled()
            current_ids = {
                table.table_id for table in self._current.tables
            }
            if not set(job.input_ids).issubset(current_ids):
                raise InputConflict(
                    "input tables were removed by a competing compaction"
                )
            job._state = JobState.COMMITTING
            if writer.entry_count == 0:
                writer.abort()
                cleanup = self._publish_locked((), set(job.input_ids))
                job._state = JobState.COMMITTED
                result: SSTable | None = None
            else:
                output = writer.publish()
                try:
                    cleanup = self._publish_locked(
                        (output,), set(job.input_ids)
                    )
                except BaseException:
                    self._safe_unlink((output.path,))
                    raise
                job._state = JobState.COMMITTED
                result = output
        self._safe_unlink(cleanup)
        return result

    def _release_job_resources(self, job: CompactionJob) -> None:
        with self._lock:
            if job._resources_released:
                return
            job._resources_released = True
            self._active_inputs.difference_update(job.input_ids)
        self._unpin(job._input_version)

    def metrics_snapshot(self) -> MetricsSnapshot:
        return self.metrics.snapshot()

    def acceptance_inputs(
        self,
        *,
        throughput_ratio: float,
        result: CompactionResult | None = None,
    ) -> AcceptanceInputs:
        snapshot = self.metrics.snapshot()
        if result is None:
            with self._lock:
                jobs = list(self._jobs.values())
            done = [job for job in jobs if job.done and job._result is not None]
            result = done[-1]._result if done else None
        disk_growth = 0.0
        if result is not None and result.committed and result.input_bytes:
            disk_growth = max(
                0.0, result.output_bytes / result.input_bytes - 1.0
            )
        return AcceptanceInputs(
            active_read_errors=snapshot.read_errors,
            resource_release_seconds=snapshot.max_resource_release_seconds,
            half_product_residue=len(self.audit_artifacts()),
            throughput_ratio=throughput_ratio,
            disk_growth_ratio=disk_growth,
        )
