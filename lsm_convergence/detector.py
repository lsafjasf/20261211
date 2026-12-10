"""Cross-layer conflict detection with safety precedence for healthy chains."""

from __future__ import annotations

from .commitlog import CommitLog
from .model import ConflictEvidence, ConflictKind, Record


class ConflictDetector:
    def __init__(self, commit_log: CommitLog) -> None:
        self.commit_log = commit_log

    def detect(self, key: str, candidates: list[Record]) -> ConflictEvidence | None:
        expected = self.commit_log.latest(key)
        if expected is None:
            return None

        active = [record for record in candidates if not record.retired]
        if not active:
            return None

        top = active[0]
        if expected.matches(top):
            return None

        candidate_ids = tuple(record.record_id for record in active)
        expected_digest = expected.digest

        if expected.is_tombstone:
            live_records = [record for record in active if not record.is_tombstone]
            if live_records:
                return ConflictEvidence(
                    key=key,
                    kind=ConflictKind.TOMBSTONE_CONFLICT,
                    expected_sequence=expected.sequence,
                    expected_digest=expected_digest,
                    candidate_ids=candidate_ids,
                    reason="committed deletion is shadowed by a live cross-layer replica",
                )
            stale_sequences = [record.sequence for record in active if record.sequence != expected.sequence]
            if stale_sequences:
                return ConflictEvidence(
                    key=key,
                    kind=ConflictKind.SEQUENCE_INVERSION,
                    expected_sequence=expected.sequence,
                    expected_digest=expected_digest,
                    candidate_ids=candidate_ids,
                    reason="tombstone layer ordering has a stale sequence",
                )
            return None

        same_sequence_divergence = [
            record
            for record in active
            if record.sequence == expected.sequence and record.digest != expected_digest
        ]
        if same_sequence_divergence:
            return ConflictEvidence(
                key=key,
                kind=ConflictKind.PAYLOAD_DIVERGENCE,
                expected_sequence=expected.sequence,
                expected_digest=expected_digest,
                candidate_ids=candidate_ids,
                reason="equal sequence carries different committed payload digests",
            )

        if any(record.sequence != expected.sequence for record in active):
            return ConflictEvidence(
                key=key,
                kind=ConflictKind.SEQUENCE_INVERSION,
                expected_sequence=expected.sequence,
                expected_digest=expected_digest,
                candidate_ids=candidate_ids,
                reason="highest-read-priority replicas do not match committed latest sequence",
            )

        return None
