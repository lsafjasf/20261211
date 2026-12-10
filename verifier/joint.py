"""Joint verification across many encoded blocks.

Stability guarantees (order, duplication and concurrency independent):
canonicalization sorts accepted records by (stream_id, sequence, block_id),
never by arrival order; byte-identical resubmissions are DUPLICATE and leave
the canonical set untouched; two different payloads under one key mark the
key CONFLICTED no matter which copy arrived first; any unexpected error is
captured as an ERROR verdict for that single item only.

Memory: only fixed-size records (ids, sequence, 32-byte digest, status) are
kept per distinct block; payloads are discarded right after the chain runs.
"""

from __future__ import annotations

import hashlib
import threading
from dataclasses import dataclass

from .blocks import BlockStatus, EncodedBlock
from .layers import VerificationChain


def _safe_attr(obj, name, default=""):
    try:
        value = getattr(obj, name, default)
    except Exception:
        return default
    return value if value is not None else default


@dataclass(frozen=True, slots=True)
class BlockRecord:
    stream_id: str
    block_id: str
    sequence: int
    sha256: str
    status: BlockStatus

    def canonical(self) -> bytes:
        return (
            f"{self.stream_id}|{self.block_id}|{self.sequence}|{self.sha256}|{self.status.value}\n"
        ).encode("utf-8")


@dataclass(frozen=True, slots=True)
class JointResult:
    verdict: str  # PASS | PASS_WITH_DUPLICATES | FAIL
    digest: str
    accepted: tuple[BlockRecord, ...]
    missing: tuple[tuple[str, int], ...]  # (stream_id, sequence)
    corrupt: tuple[BlockRecord, ...]
    duplicate_count: int
    error_count: int


@dataclass(slots=True)
class _KeyState:
    record: BlockRecord | None = None  # canonical accepted copy
    conflicted: bool = False
    duplicates: int = 0
    corrupt_sequence: int | None = None  # min sequence among conflicting items

    def mark_corrupt(self, sequence: int) -> None:
        self.conflicted = True
        if self.corrupt_sequence is None or sequence < self.corrupt_sequence:
            self.corrupt_sequence = sequence


class JointVerifier:
    """Accumulates per-block verdicts and folds them into one joint result."""

    def __init__(
        self,
        chain: VerificationChain,
        expected_sequences: dict[str, int] | None = None,
    ) -> None:
        self._chain = chain
        self._expected = expected_sequences or {}
        self._states: dict[tuple[str, str], _KeyState] = {}
        self._errors: list[BlockRecord] = []
        self._lock = threading.Lock()

    def submit(self, block: EncodedBlock) -> BlockStatus:
        """Verify one block; safe to call from multiple threads."""
        try:
            return self._submit_inner(block)
        except Exception:  # isolation: one bad item never escapes
            record = BlockRecord(
                _safe_attr(block, "stream_id"),
                _safe_attr(block, "block_id"),
                _safe_attr(block, "sequence", -1),
                "",
                BlockStatus.ERROR,
            )
            with self._lock:
                self._errors.append(record)
            return BlockStatus.ERROR

    def _submit_inner(self, block: EncodedBlock) -> BlockStatus:
        result = self._chain.verify(block)
        key = (block.stream_id, block.block_id)
        with self._lock:
            state = self._states.setdefault(key, _KeyState())
            if not result.passed:
                # Any corrupt copy taints the key, whoever arrived first.
                state.mark_corrupt(block.sequence)
                return BlockStatus.CORRUPT
            if state.conflicted:
                return BlockStatus.CORRUPT
            if state.record is None:
                state.record = BlockRecord(
                    block.stream_id, block.block_id, block.sequence,
                    block.sha256, BlockStatus.OK,
                )
                return BlockStatus.OK
            if state.record.sha256 == block.sha256 and state.record.sequence == block.sequence:
                state.duplicates += 1
                return BlockStatus.DUPLICATE
            # Same key, different content: order-independent conflict.
            state.mark_corrupt(state.record.sequence)
            state.mark_corrupt(block.sequence)
            return BlockStatus.CORRUPT

    def finalize(self) -> JointResult:
        """Fold all submissions into one deterministic joint result."""
        with self._lock:
            states = list(self._states.items())
            errors = list(self._errors)

        accepted: list[BlockRecord] = []
        corrupt: list[BlockRecord] = []
        duplicate_count = 0
        for (stream_id, _block_id), state in states:
            duplicate_count += state.duplicates
            if state.conflicted:
                sequence = (
                    state.corrupt_sequence
                    if state.corrupt_sequence is not None
                    else (state.record.sequence if state.record else -1)
                )
                corrupt.append(
                    BlockRecord(stream_id, _block_id, sequence, "", BlockStatus.CORRUPT)
                )
            elif state.record is not None:
                accepted.append(state.record)

        accepted.sort(key=lambda r: (r.stream_id, r.sequence, r.block_id))
        corrupt.sort(key=lambda r: (r.stream_id, r.sequence, r.block_id))
        missing = self._find_missing(accepted)

        has_defect = bool(missing or corrupt or errors)
        if has_defect:
            verdict = "FAIL"
        elif duplicate_count:
            verdict = "PASS_WITH_DUPLICATES"
        else:
            verdict = "PASS"

        digest = self._digest(accepted, corrupt, missing, duplicate_count, len(errors))
        return JointResult(
            verdict=verdict,
            digest=digest,
            accepted=tuple(accepted),
            missing=tuple(missing),
            corrupt=tuple(corrupt),
            duplicate_count=duplicate_count,
            error_count=len(errors),
        )

    def _find_missing(self, accepted: list[BlockRecord]) -> list[tuple[str, int]]:
        per_stream: dict[str, set[int]] = {}
        for record in accepted:
            per_stream.setdefault(record.stream_id, set()).add(record.sequence)
        missing: list[tuple[str, int]] = []
        for stream_id in sorted(per_stream):
            seen = per_stream[stream_id]
            upper = self._expected.get(stream_id, max(seen) + 1)
            for sequence in range(upper):
                if sequence not in seen:
                    missing.append((stream_id, sequence))
        for stream_id, count in sorted(self._expected.items()):
            if stream_id not in per_stream:
                missing.extend((stream_id, sequence) for sequence in range(count))
        return missing

    @staticmethod
    def _digest(
        accepted: list[BlockRecord],
        corrupt: list[BlockRecord],
        missing: list[tuple[str, int]],
        duplicate_count: int,
        error_count: int,
    ) -> str:
        hasher = hashlib.sha256()
        for record in accepted:
            hasher.update(record.canonical())
        for record in corrupt:
            hasher.update(record.canonical())
        for stream_id, sequence in missing:
            hasher.update(f"missing|{stream_id}|{sequence}\n".encode("utf-8"))
        hasher.update(f"duplicates={duplicate_count};errors={error_count}".encode("utf-8"))
        return hasher.hexdigest()
