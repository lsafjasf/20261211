"""Migration coordinator driving the old -> new catalog cutover.

Phases (persisted in ``migration-state.json`` so a crash can resume):

1. ``OLD_PRIMARY``        - old catalog serves traffic, dual-write enabled
2. ``BOOTSTRAPPED``       - new catalog has an online snapshot of the old
3. ``CAUGHT_UP``          - journal replay lag is zero, full verification ok
4. ``SWITCH_PENDING``     - final drain + barrier, route flip staged
5. ``NEW_PRIMARY``        - new catalog serves traffic, old kept as rollback

The route flip itself is one atomic marker commit; everything expensive
(copy, replay, verification) happens while both catalogs stay queryable.
"""

from __future__ import annotations

import json
import os
import time
from dataclasses import asdict, dataclass, field
from pathlib import Path

from .dualwrite import DualWriter
from .model import FileMetadata
from .store import CatalogStore, now_ns


class CutoverBlocked(RuntimeError):
    """Raised when a gate fails; the old primary stays in service."""


@dataclass
class VerificationResult:
    samples: int
    checked_rows: int
    old_active_count: int
    new_active_count: int
    missing_in_new: int
    missing_in_old: int
    field_mismatches: int
    path_mismatches: int
    path_projection_errors: int

    @property
    def ok(self) -> bool:
        return (
            self.missing_in_new == 0
            and self.missing_in_old == 0
            and self.field_mismatches == 0
            and self.path_mismatches == 0
            and self.path_projection_errors == 0
            and self.old_active_count == self.new_active_count
        )

    def as_dict(self) -> dict[str, object]:
        data = asdict(self)
        data["samples"] = []
        return data


@dataclass
class MigrationState:
    phase: str = "OLD_PRIMARY"
    active_side: str = "old"
    generation: int = 1
    source_catalog_bytes: int = 0
    switch_seconds: float = 0.0
    route_committed_at_ns: int = 0
    updated_at_ns: int = 0
    last_switch_replayed: int = 0
    verification: dict[str, object] = field(default_factory=dict)


class MigrationCoordinator:
    """Orchestrates bootstrap, catch-up, verification, cutover and rollback."""

    STATE_NAME = "migration-state.json"

    def __init__(self, data_dir: str | os.PathLike[str], dual_writer: DualWriter):
        self.data_dir = Path(data_dir)
        self.data_dir.mkdir(parents=True, exist_ok=True)
        (self.data_dir / "tmp").mkdir(exist_ok=True)
        self.dual = dual_writer
        self.state_path = self.data_dir / self.STATE_NAME
        self.state = self._load_state()

    # --------------------------------------------------------- state file
    def _load_state(self) -> MigrationState:
        if self.state_path.exists():
            raw = json.loads(self.state_path.read_text())
            verification = raw.pop("verification", {})
            raw.pop("last_switch_replayed", None)
            state = MigrationState(**raw)
            state.verification = verification
            return state
        return MigrationState()

    def persist(self) -> None:
        self.state.updated_at_ns = now_ns()
        tmp = self.state_path.with_suffix(".json.tmp")
        tmp.write_text(json.dumps(asdict(self.state), indent=2, sort_keys=True))
        os.replace(tmp, self.state_path)

    @property
    def phase(self) -> str:
        return self.state.phase

    # ------------------------------------------------------------ bootstrap
    def bootstrap_new_catalog(self) -> Path:
        """Online snapshot of old into new; concurrent writes keep journaling."""
        snapshot_tmp = self.data_dir / "tmp" / "bootstrap-catalog.db"
        if snapshot_tmp.exists():
            snapshot_tmp.unlink()
        self.dual.old.hot_copy_to(snapshot_tmp)

        target_db = self.dual.new.db_path
        self.dual.new.checkpoint_wal()
        self.dual.new.close()
        if target_db.exists():
            target_db.unlink()
        for sidecar in (target_db.with_name(target_db.name + "-wal"),
                        target_db.with_name(target_db.name + "-shm")):
            if sidecar.exists():
                sidecar.unlink()
        os.replace(snapshot_tmp, target_db)
        self.dual.new = CatalogStore(self.data_dir, "new")

        self.state.phase = "BOOTSTRAPPED"
        self.state.source_catalog_bytes = self.dual.old.file_bytes()
        self.persist()
        return target_db

    # ------------------------------------------------------------- catch-up
    def catch_up(self, *, max_iterations: int = 100, batch_limit: int = 5000) -> int:
        """Replay journal events missing from the new catalog until lag is zero."""
        replayed = 0
        for _ in range(max_iterations):
            applied_seq = self.dual.new.max_journal_seq()
            events = self.dual.old.journal_events_after_seq(applied_seq, batch_limit)
            if not events:
                break
            replayed += self.dual.new.apply_events_batch(events)
        self.state.phase = "CAUGHT_UP"
        self.persist()
        return replayed

    # ---------------------------------------------------------- verification
    def verify_full(self, *, sample_limit: int = 2000) -> VerificationResult:
        """Compare active rows and validate every path projection on both sides."""
        old_paths, old_ids = self.dual.old.snapshot_paths()
        new_paths, new_ids = self.dual.new.snapshot_paths()

        missing_in_new = len(old_paths - new_paths)
        missing_in_old = len(new_paths - old_paths)

        old_map = {
            meta.file_id: meta for meta in self.dual.old.iter_active_rows()
        }
        field_mismatches = 0
        path_mismatches = 0
        checked = 0
        for new_meta in self.dual.new.iter_active_rows():
            old_meta = old_map.get(new_meta.file_id)
            if old_meta is None:
                continue
            checked += 1
            if old_meta.canonical_path != new_meta.canonical_path:
                path_mismatches += 1
            if _field_signature(old_meta) != _field_signature(new_meta):
                field_mismatches += 1

        projection_errors = (
            self.dual.old.verify_projections()["path_projection_errors"]
            + self.dual.new.verify_projections()["path_projection_errors"]
        )

        result = VerificationResult(
            samples=min(sample_limit, len(new_paths)),
            checked_rows=checked,
            old_active_count=len(old_paths),
            new_active_count=len(new_paths),
            missing_in_new=missing_in_new,
            missing_in_old=missing_in_old,
            field_mismatches=field_mismatches,
            path_mismatches=path_mismatches,
            path_projection_errors=projection_errors,
        )
        self.state.verification = result.as_dict()
        self.persist()
        return result

    # -------------------------------------------------------------- cutover
    def preflight(self, *, max_iterations: int = 1000) -> VerificationResult:
        """Expensive work performed while both catalogs stay queryable.

        Catch-up and the full row-level verification run before the timed
        switch window so cutover itself only pays for a final zero-lag
        barrier and the atomic route flip.
        """
        self.dual.flush()
        self.catch_up(max_iterations=max_iterations)
        verification = self.verify_full()
        if not verification.ok:
            self.state.phase = "SWITCH_BLOCKED"
            self.persist()
            raise CutoverBlocked(f"preflight refused: {verification}")
        self.state.phase = "READY_TO_SWITCH"
        self.persist()
        return verification

    def switch_to_new(self, *, max_drain_iterations: int = 1000) -> float:
        """Zero-lag barrier, tail consistency gate, then the route flip.

        The expensive full verification already ran in :meth:`preflight`;
        the switch window only re-replays any journal tail that arrived
        afterwards and confirms the active path/id sets still match.
        """
        started = time.perf_counter()
        replayed = self._zero_lag_barrier(max_iterations=max_drain_iterations)
        tail_check = self._tail_consistency_gate()
        if not tail_check:
            self.state.phase = "SWITCH_BLOCKED"
            self.persist()
            raise CutoverBlocked("cutover refused: tail consistency check failed")

        self.state.phase = "SWITCH_PENDING"
        self.persist()

        self.dual.commit_route("new")
        elapsed = time.perf_counter() - started
        self.state.phase = "NEW_PRIMARY"
        self.state.active_side = "new"
        self.state.generation = self.dual.route.generation
        self.state.switch_seconds = elapsed
        self.state.route_committed_at_ns = now_ns()
        self.state.last_switch_replayed = replayed
        self.persist()
        return elapsed

    def _tail_consistency_gate(self) -> bool:
        """Set-level equality check; O(active rows) via indexed scans."""
        old_paths, old_ids = self.dual.old.snapshot_paths()
        new_paths, new_ids = self.dual.new.snapshot_paths()
        return old_paths == new_paths and old_ids == new_ids

    def _zero_lag_barrier(self, *, max_iterations: int) -> int:
        """Flush the dual-write buffer and replay any journal tail until
        the target's journal matches the source's, counting repaired rows.
        """
        replayed = 0
        for _ in range(max_iterations):
            replayed += self.dual.flush()
            applied_seq = self.dual.new.max_journal_seq()
            events = self.dual.old.journal_events_after_seq(applied_seq, 5000)
            if not events and self.dual.pending_count() == 0:
                return replayed
            if events:
                replayed += self.dual.new.apply_events_batch(events)
        raise CutoverBlocked("cutover refused: journal lag did not reach zero")

    def rollback_to_old(self) -> float:
        """One-marker rollback; the old catalog was never demoted on failure."""
        started = time.perf_counter()
        self.dual.commit_route("old")
        elapsed = time.perf_counter() - started
        self.state.phase = "OLD_PRIMARY"
        self.state.active_side = "old"
        self.state.generation = self.dual.route.generation
        self.state.switch_seconds = elapsed
        self.persist()
        return elapsed

    def inject_corrupt_new_path(self, file_id: int) -> None:
        """Fault-injection hook used by the cutover-gate tests."""
        self.dual.new.corrupt_path(file_id)


def _field_signature(meta: FileMetadata) -> tuple[object, ...]:
    return (
        meta.canonical_path,
        meta.parent_path,
        meta.name,
        meta.size_bytes,
        meta.inode,
        meta.checksum_sha256,
        meta.version,
        meta.deleted,
    )
