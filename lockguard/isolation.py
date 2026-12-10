from __future__ import annotations

import threading
from dataclasses import dataclass, field
from typing import Any

from .metrics import percentile
from .model import IsolationState


@dataclass(frozen=True, slots=True)
class IsolationConfig:
    max_delay_ms: float = 200.0
    target_interval_ms: float = 80.0
    default_ttl_ms: float = 20_000.0
    clock: Any = None


@dataclass(frozen=True, slots=True)
class PacedAdmission:
    path: str
    isolated: bool
    delay_ms: float
    scheduled_at_ms: float
    state: IsolationState

    def to_dict(self) -> dict[str, Any]:
        return {
            "path": self.path,
            "isolated": self.isolated,
            "delay_ms": round(self.delay_ms, 3),
            "scheduled_at_ms": round(self.scheduled_at_ms, 2),
            "state": self.state.value,
        }


@dataclass(slots=True)
class _PathIsolation:
    path: str
    activated_at_ms: float
    expires_at_ms: float | None
    score: float
    reason: str
    delays_ms: list[float] = field(default_factory=list)
    admissions: int = 0
    capped_admissions: int = 0


class IsolationController:
    """Per-path admission shaper with a hard bounded extra delay.

    The controller is intentionally independent from the detector.  A
    detector only publishes a path decision; all request-path admission goes
    through :meth:`admit`, which makes the same core usable by the deterministic
    simulator and a real threaded service.
    """

    def __init__(self, config: IsolationConfig | None = None) -> None:
        self.config = config or IsolationConfig()
        self._lock = threading.RLock()
        self._paths: dict[str, _PathIsolation] = {}
        self._next_release_ms: dict[str, float] = {}
        self.activation_events: list[dict[str, Any]] = []
        self.release_events: list[dict[str, Any]] = []

    def activate(
        self,
        path: str,
        now_ms: float,
        *,
        score: float = 0.0,
        reason: str = "",
        ttl_ms: float | None = None,
    ) -> _PathIsolation:
        ttl = self.config.default_ttl_ms if ttl_ms is None else ttl_ms
        with self._lock:
            existing = self._paths.get(path)
            if existing is not None and existing.expires_at_ms is not None and existing.expires_at_ms > now_ms:
                existing.expires_at_ms = now_ms + ttl
                existing.score = max(existing.score, score)
                return existing
            record = _PathIsolation(
                path=path,
                activated_at_ms=now_ms,
                expires_at_ms=None if ttl is None else now_ms + ttl,
                score=score,
                reason=reason,
            )
            self._paths[path] = record
            self._next_release_ms[path] = now_ms
            event = {
                "path": path,
                "activated_at_ms": round(now_ms, 2),
                "ttl_ms": ttl,
                "score": round(score, 4),
                "reason": reason,
            }
            self.activation_events.append(event)
            return record

    def release(self, path: str, now_ms: float, *, reason: str = "evidence_cleared") -> bool:
        with self._lock:
            record = self._paths.pop(path, None)
            self._next_release_ms.pop(path, None)
            if record is None:
                return False
            self.release_events.append({
                "path": path,
                "released_at_ms": round(now_ms, 2),
                "reason": reason,
                "admissions": record.admissions,
            })
            return True

    def is_isolated(self, path: str, now_ms: float) -> bool:
        with self._lock:
            record = self._paths.get(path)
            if record is None:
                return False
            if record.expires_at_ms is not None and record.expires_at_ms <= now_ms:
                self._paths.pop(path, None)
                self._next_release_ms.pop(path, None)
                return False
            return True

    def active_paths(self, now_ms: float) -> tuple[str, ...]:
        with self._lock:
            expired = [
                path
                for path, record in self._paths.items()
                if record.expires_at_ms is not None and record.expires_at_ms <= now_ms
            ]
            for path in expired:
                self._paths.pop(path, None)
                self._next_release_ms.pop(path, None)
            return tuple(sorted(self._paths))

    def admit(self, path: str, arrival_ms: float) -> PacedAdmission:
        with self._lock:
            isolated = self.is_isolated(path, arrival_ms)
            if not isolated:
                return PacedAdmission(
                    path=path,
                    isolated=False,
                    delay_ms=0.0,
                    scheduled_at_ms=arrival_ms,
                    state=IsolationState.HEALTHY,
                )
            record = self._paths[path]
            record.admissions += 1
            next_slot = self._next_release_ms.get(path, arrival_ms)
            raw_delay = max(0.0, next_slot - arrival_ms)
            if raw_delay <= self.config.max_delay_ms:
                delay = raw_delay
                scheduled_at = arrival_ms + delay
            else:
                delay = self.config.max_delay_ms
                scheduled_at = arrival_ms + delay
                record.capped_admissions += 1
            record.delays_ms.append(delay)
            self._next_release_ms[path] = scheduled_at + self.config.target_interval_ms
            return PacedAdmission(
                path=path,
                isolated=True,
                delay_ms=delay,
                scheduled_at_ms=scheduled_at,
                state=IsolationState.ISOLATED,
            )

    def delay_stats(self, path: str | None = None) -> dict[str, Any]:
        with self._lock:
            paths = [path] if path else sorted(self._paths)
            result: dict[str, Any] = {}
            all_delays: list[float] = []
            for current in paths:
                record = self._paths.get(current)
                if record is None:
                    continue
                delays = record.delays_ms
                all_delays.extend(delays)
                result[current] = {
                    "admissions": record.admissions,
                    "capped_admissions": record.capped_admissions,
                    "delay_p50_ms": round(percentile(delays, 0.50), 3),
                    "delay_p99_ms": round(percentile(delays, 0.99), 3),
                    "delay_max_ms": round(max(delays), 3) if delays else 0.0,
                    "max_allowed_ms": self.config.max_delay_ms,
                }
            if path is None:
                result["_all"] = {
                    "admissions": sum(item["admissions"] for key, item in result.items() if not key.startswith("_")),
                    "delay_p99_ms": round(percentile(all_delays, 0.99), 3),
                    "delay_max_ms": round(max(all_delays), 3) if all_delays else 0.0,
                    "max_allowed_ms": self.config.max_delay_ms,
                }
            return result

    def snapshot(self, now_ms: float) -> dict[str, Any]:
        return {
            "active_paths": list(self.active_paths(now_ms)),
            "config": {
                "max_delay_ms": self.config.max_delay_ms,
                "target_interval_ms": self.config.target_interval_ms,
                "default_ttl_ms": self.config.default_ttl_ms,
            },
            "activations": list(self.activation_events),
            "releases": list(self.release_events),
            "delay_stats": self.delay_stats(),
        }
