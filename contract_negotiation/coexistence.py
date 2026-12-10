"""Retention policy for an old consumer during a simultaneous upgrade."""

from __future__ import annotations

from dataclasses import dataclass

from .protocol import V1

DEFAULT_LEGACY_COEXISTENCE_SECONDS = 10 * 60.0


@dataclass(frozen=True)
class CoexistenceWindow:
    """Immutable deadline policy for one superseded contract version.

    ``cutover_at`` and ``now`` use the same monotonic clock domain.  The old
    version remains available through the full configured window; the boundary
    is checked inclusively so a consumer started at cutover has exactly 600
    seconds.
    """

    legacy_version: int = V1
    cutover_at: float = 0.0
    window_seconds: float = DEFAULT_LEGACY_COEXISTENCE_SECONDS

    @property
    def deadline(self) -> float:
        return self.cutover_at + self.window_seconds

    def remaining_seconds(self, now: float) -> float:
        return max(0.0, self.deadline - now)

    def is_available(self, version: int, now: float) -> bool:
        if version != self.legacy_version:
            return True
        return now <= self.deadline

    def boundary_audit(self) -> dict[str, object]:
        probes = (
            (self.cutover_at, True),
            (self.deadline - 0.001, True),
            (self.deadline, True),
            (self.deadline + 0.001, False),
        )
        observed = [
            {
                "at_seconds": round(at, 3),
                "available": self.is_available(self.legacy_version, at),
                "expected_available": expected,
                "ok": self.is_available(self.legacy_version, at) is expected,
            }
            for at, expected in probes
        ]
        return {
            "legacy_version": self.legacy_version,
            "window_seconds": self.window_seconds,
            "deadline_seconds": self.deadline,
            "probes": observed,
            "passed": all(probe["ok"] for probe in observed),
        }


@dataclass
class VersionRetentionRegistry:
    """Tracks per-version retirement deadlines for operational diagnostics."""

    legacy_window_seconds: float = DEFAULT_LEGACY_COEXISTENCE_SECONDS
    deadlines: dict[int, float] | None = None

    def mark_cutover(self, active_version: int, now: float) -> dict[int, float]:
        deadlines = dict(self.deadlines or {})
        for version in (1, 2):
            if version != active_version:
                deadlines[version] = now + self.legacy_window_seconds
        self.deadlines = deadlines
        return dict(deadlines)

    def is_available(self, version: int, now: float) -> bool:
        deadline = (self.deadlines or {}).get(version)
        return deadline is None or now <= deadline

    def remaining_seconds(self, version: int, now: float) -> float | None:
        deadline = (self.deadlines or {}).get(version)
        return None if deadline is None else max(0.0, deadline - now)
