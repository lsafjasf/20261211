"""Online dual-write routing for read-heavy catalog migration.

Writes always commit to the current primary first. The future primary is
fed through a bounded buffer and drained in single-transaction batches,
which keeps the extra write cost below the 15% budget instead of paying a
second fsync per operation. Reads are served from the primary while both
sides remain independently queryable for shadow verification.
"""

from __future__ import annotations
import statistics
import time
from dataclasses import dataclass, field

from .model import ChangeEvent, FileMetadata
from .store import CatalogStore


@dataclass(frozen=True)
class RoutingConfig:
    """Atomic traffic-ownership marker; the generation bumps on every flip."""

    active_side: str
    generation: int


@dataclass
class DualWriteStats:
    operations: int = 0
    target_apply_failures: int = 0
    write_failures: int = 0
    drain_latencies_ms: list[float] = field(default_factory=list)

    @property
    def drain_ms_median(self) -> float:
        return statistics.median(self.drain_latencies_ms) if self.drain_latencies_ms else 0.0


class DualWriter:
    """Owns the old/new pair and the migration traffic routing."""

    def __init__(
        self,
        old_store: CatalogStore,
        new_store: CatalogStore,
        *,
        target_batch_size: int = 256,
    ):
        self.old = old_store
        self.new = new_store
        self.target_batch_size = max(1, int(target_batch_size))
        self.route = RoutingConfig(active_side="old", generation=1)
        self._pending: list[ChangeEvent] = []
        self.stats = DualWriteStats()
        self.auto_drain = True

    # ------------------------------------------------------------- routing
    @property
    def primary(self) -> CatalogStore:
        return self.old if self.route.active_side == "old" else self.new

    @property
    def secondary(self) -> CatalogStore:
        return self.new if self.route.active_side == "old" else self.old

    def commit_route(self, active_side: str) -> RoutingConfig:
        if active_side not in ("old", "new"):
            raise ValueError("active_side must be 'old' or 'new'")
        if active_side != self.route.active_side:
            self.route = RoutingConfig(
                active_side=active_side, generation=self.route.generation + 1
            )
        return self.route

    # -------------------------------------------------------------- writes
    def write(self, event: ChangeEvent) -> None:
        """Commit primary, then buffer the same event for the secondary."""
        self.stats.operations += 1
        try:
            self.primary.apply_event(event)
        except Exception:
            self.stats.write_failures += 1
            raise
        self._pending.append(event)
        if self.auto_drain and len(self._pending) >= self.target_batch_size:
            self.drain()

    def suspend_target_drain(self) -> None:
        """Hold secondary writes so the switch barrier performs the replay."""
        self.auto_drain = False

    def resume_target_drain(self) -> None:
        self.auto_drain = True
        self.flush()

    def drain(self) -> int:
        """Flush buffered events to the secondary in one transaction."""
        if not self._pending:
            return 0
        batch = self._pending
        self._pending = []
        started = time.perf_counter()
        try:
            self.secondary.apply_events_batch(batch)
        except Exception:
            self.stats.target_apply_failures += 1
            self._pending = batch + self._pending
            raise
        self.stats.drain_latencies_ms.append(
            (time.perf_counter() - started) * 1000.0
        )
        return len(batch)

    def flush(self) -> int:
        flushed = 0
        while self._pending:
            flushed += self.drain()
        return flushed

    def pending_count(self) -> int:
        return len(self._pending)

    # --------------------------------------------------------------- reads
    def read(self, path: str) -> FileMetadata | None:
        return self.primary.get_by_path(path)

    def read_side(self, side: str, path: str) -> FileMetadata | None:
        store = self.old if side == "old" else self.new
        return store.get_by_path(path)

    def shadow_check(self, sample_paths: list[str]) -> dict[str, int]:
        """Compare both sides over a sample; misses/mismatches must be zero."""
        self.flush()
        misses = 0
        mismatches = 0
        for path in sample_paths:
            old_meta = self.old.get_by_path(path)
            new_meta = self.new.get_by_path(path)
            if old_meta is None and new_meta is None:
                misses += 1
                continue
            if old_meta is None or new_meta is None:
                mismatches += 1
                continue
            if _comparison_tuple(old_meta) != _comparison_tuple(new_meta):
                mismatches += 1
        return {
            "checks": len(sample_paths),
            "misses": misses,
            "mismatches": mismatches,
        }


def _comparison_tuple(meta: FileMetadata) -> tuple[object, ...]:
    return (
        meta.file_id,
        meta.canonical_path,
        meta.parent_path,
        meta.name,
        meta.size_bytes,
        meta.inode,
        meta.checksum_sha256,
        meta.version,
        meta.deleted,
    )


# ------------------------------------------------------------- benchmarking
@dataclass
class CostReport:
    rounds: int
    ops_per_round: int
    baseline_total_ms_median: float
    dual_total_ms_median: float
    batch_drain_ms_median: float
    ratio: float
    baseline_read_misses: int
    dual_read_misses: int


def measure_write_cost(
    data_dir,
    *,
    rounds: int,
    ops_per_round: int,
    write_fraction: float,
    event_factory,
    read_paths: list[str] | None = None,
) -> CostReport:
    """Compare single-catalog cost against batched dual-write cost.

    ``event_factory(round_index, op_index)`` builds deterministic events so
    both modes execute the identical logical workload.
    """

    from pathlib import Path

    write_every = max(1, int(round(1.0 / write_fraction)))
    root = Path(data_dir)
    read_paths = list(dict.fromkeys(read_paths or []))

    def plan(round_index: int) -> list[tuple[str, ChangeEvent]]:
        steps: list[tuple[str, ChangeEvent]] = []
        for op_index in range(ops_per_round):
            event = event_factory(round_index, op_index)
            if op_index % write_every == 0:
                steps.append(("write", event))
            else:
                path = read_paths[op_index % len(read_paths)] if read_paths else event.payload["path"]
                steps.append(("read", path))
        return steps

    baseline_dir = root / "baseline"
    baseline_store = CatalogStore(baseline_dir, "old")
    _preload_read_paths(baseline_store, read_paths)
    baseline_totals: list[float] = []
    baseline_misses = 0
    for round_index in range(rounds):
        started = time.perf_counter()
        for kind, payload in plan(round_index):
            if kind == "write":
                event = payload
                baseline_store.apply_event(event)
            elif baseline_store.get_by_path(payload) is None:
                baseline_misses += 1
        baseline_totals.append((time.perf_counter() - started) * 1000.0)
    baseline_store.close()

    dual_dir = root / "dual"
    dual_old = CatalogStore(dual_dir, "old")
    dual_new = CatalogStore(dual_dir, "new")
    _preload_read_paths(dual_old, read_paths)
    dual_writer = DualWriter(dual_old, dual_new)
    dual_totals: list[float] = []
    read_misses = 0
    for round_index in range(rounds):
        started = time.perf_counter()
        for kind, payload in plan(round_index):
            if kind == "write":
                event = payload
                dual_writer.write(event)
            elif dual_writer.read(payload) is None:
                read_misses += 1
        dual_writer.flush()
        dual_totals.append((time.perf_counter() - started) * 1000.0)
    dual_old.close()
    dual_new.close()

    return CostReport(
        rounds=rounds,
        ops_per_round=ops_per_round,
        baseline_total_ms_median=statistics.median(baseline_totals),
        dual_total_ms_median=statistics.median(dual_totals),
        batch_drain_ms_median=dual_writer.stats.drain_ms_median,
        ratio=statistics.median(dual_totals) / statistics.median(baseline_totals),
        baseline_read_misses=baseline_misses,
        dual_read_misses=read_misses,
    )


def _preload_read_paths(store: CatalogStore, read_paths: list[str]) -> None:
    if not read_paths:
        return
    from hashlib import sha256
    from .model import FileMetadata

    rows = []
    for index, path in enumerate(read_paths):
        rows.append(
            FileMetadata.from_values(
                file_id=95_000_000 + index,
                path=path,
                size_bytes=4096,
                inode=96_000_000 + index,
                checksum_sha256=sha256(path.encode()).hexdigest(),
                version=1,
                updated_at_ns=1_796_900_000_000_000_000 + index,
            )
        )
    store.bulk_seed(rows)
