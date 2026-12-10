"""Append-oriented commit log used as the authoritative latest-version index."""

from __future__ import annotations

import time

from .model import CommittedVersion


class CommitLog:
    def __init__(self) -> None:
        self._latest: dict[str, CommittedVersion] = {}
        self._entries: list[CommittedVersion] = []

    def commit(
        self,
        key: str,
        sequence: int,
        value: bytes | None,
        committed_at: float | None = None,
        commit_id: str | None = None,
    ) -> CommittedVersion:
        previous = self._latest.get(key)
        if previous is not None and sequence < previous.sequence:
            raise ValueError(f"commit sequence regression for {key!r}")
        timestamp = time.time() if committed_at is None else committed_at
        version = CommittedVersion(
            key=key,
            sequence=sequence,
            value=value,
            committed_at=timestamp,
            commit_id=commit_id or f"commit-{key}-{sequence}",
        )
        self._latest[key] = version
        self._entries.append(version)
        return version

    def latest(self, key: str) -> CommittedVersion | None:
        return self._latest.get(key)

    def keys(self) -> set[str]:
        return set(self._latest)

    def entries(self) -> tuple[CommittedVersion, ...]:
        return tuple(self._entries)

    def __len__(self) -> int:
        return len(self._latest)
