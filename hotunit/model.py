"""Logical hot units, sticky sessions, and cache ownership.

The key invariant is that placement (``cpu_mask``) is never part of the
session or cache identity.  A migration may only change ``cpu_mask``.
"""

from __future__ import annotations

import hashlib
from dataclasses import dataclass, field

CpuMask = frozenset[int]


@dataclass(slots=True)
class CacheShard:
    """A cache partition owned by exactly one logical hot unit."""

    shard_id: str
    owner_unit_id: str
    ownership_token: str
    entries: dict[str, int] = field(default_factory=dict)
    hits: int = 0
    misses: int = 0

    def __post_init__(self) -> None:
        if not self.owner_unit_id:
            raise ValueError("cache shard must have an owner")
        if not self.ownership_token:
            raise ValueError("cache shard must have an ownership token")

    def lookup(self, unit_id: str, key: str) -> int | None:
        if unit_id != self.owner_unit_id:
            raise PermissionError(
                f"unit {unit_id} does not own cache shard {self.shard_id}"
            )
        value = self.entries.get(key)
        if value is None:
            self.misses += 1
        else:
            self.hits += 1
        return value

    def store(self, unit_id: str, key: str, value: int) -> None:
        if unit_id != self.owner_unit_id:
            raise PermissionError(
                f"unit {unit_id} does not own cache shard {self.shard_id}"
            )
        self.entries[key] = value

    def content_digest(self) -> str:
        digest = hashlib.blake2b(digest_size=16)
        for key in sorted(self.entries):
            digest.update(key.encode())
            digest.update(b"\0")
            digest.update(str(self.entries[key]).encode())
            digest.update(b"\0")
        return digest.hexdigest()


@dataclass(slots=True)
class Session:
    """Immutable binding from a request session to a logical hot unit."""

    session_id: str
    unit_id: str
    cache_shard_id: str

    def __post_init__(self) -> None:
        if not self.session_id or not self.unit_id or not self.cache_shard_id:
            raise ValueError("session binding fields must be non-empty")


@dataclass(slots=True)
class HotUnit:
    """One logical execution context with a mutable CPU placement."""

    unit_id: str
    cpu_mask: CpuMask
    cache: CacheShard
    in_flight: int = 0
    queue_depth: int = 0
    served: int = 0
    placement_epoch: int = 0
    draining: bool = False
    ready_at: float = 0.0

    def __post_init__(self) -> None:
        if self.cache.owner_unit_id != self.unit_id:
            raise ValueError("unit and cache shard owner must agree")
        self.set_cpu_mask(self.cpu_mask)

    def set_cpu_mask(self, mask: CpuMask) -> None:
        if not mask:
            raise ValueError("cpu mask cannot be empty")
        self.cpu_mask = frozenset(mask)


class ExecutionHub:
    """Routes sessions to logical units and guards identity invariants."""

    def __init__(self, units: list[HotUnit]) -> None:
        if not units:
            raise ValueError("at least one hot unit is required")
        self.units = {unit.unit_id: unit for unit in units}
        if len(self.units) != len(units):
            raise ValueError("duplicate unit_id")
        self.sessions: dict[str, Session] = {}

    def bind_session(self, session_id: str, unit_id: str) -> Session:
        if session_id in self.sessions:
            raise ValueError(f"session {session_id} already bound")
        unit = self.units[unit_id]
        session = Session(session_id, unit_id, unit.cache.shard_id)
        self.sessions[session_id] = session
        return session

    def bind_sessions_balanced(self, per_unit: int) -> list[Session]:
        sessions: list[Session] = []
        for unit in self.units.values():
            for index in range(per_unit):
                session_id = f"{unit.unit_id}-s{index:03d}"
                sessions.append(self.bind_session(session_id, unit.unit_id))
        return sessions

    def route(self, session_id: str) -> HotUnit:
        session = self.sessions[session_id]
        return self.units[session.unit_id]

    def touch(self, session_id: str, key: str) -> int | None:
        session = self.sessions[session_id]
        unit = self.units[session.unit_id]
        return unit.cache.lookup(unit.unit_id, key)

    def identity_snapshot(self, unit_id: str) -> tuple:
        unit = self.units[unit_id]
        session_rows = tuple(
            sorted(
                (sid, s.unit_id, s.cache_shard_id)
                for sid, s in self.sessions.items()
                if s.unit_id == unit_id
            )
        )
        return (
            unit_id,
            session_rows,
            unit.cache.shard_id,
            unit.cache.owner_unit_id,
            unit.cache.ownership_token,
            unit.cache.content_digest(),
        )

    def identity_unchanged(self, unit_id: str, before: tuple) -> bool:
        return self.identity_snapshot(unit_id) == before
