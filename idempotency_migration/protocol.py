from __future__ import annotations

import time
from dataclasses import dataclass
from typing import Callable

from .effects import IdempotentEffectLog
from .model import (
    IdempotencyRecord,
    IdempotentRequest,
    RecordState,
    ResponseSnapshot,
)
from .store import ClusterStore


class WorkerCrash(RuntimeError):
    """Raised by the simulator after a durable effect but before completion."""


class CasConflict(RuntimeError):
    pass


class BusinessRejection(RuntimeError):
    def __init__(self, status: int, body: bytes = b"") -> None:
        super().__init__(f"business rejection {status}")
        self.status = status
        self.body = body


@dataclass
class ClaimOutcome:
    record: IdempotencyRecord
    action: str


@dataclass
class HandleResult:
    action: str
    record: IdempotencyRecord
    response: ResponseSnapshot | None = None
    effect_event: object | None = None


class MonotonicClock:
    def now(self) -> float:
        return time.monotonic()


class VirtualClock:
    def __init__(self, start: float = 1_000_000.0) -> None:
        self._now = start

    def now(self) -> float:
        return self._now

    def advance(self, seconds: float) -> float:
        self._now += seconds
        return self._now


class IdempotencyService:
    """Single-request idempotency protocol over a ClusterStore."""

    def __init__(
        self,
        store: ClusterStore,
        effects: IdempotentEffectLog,
        clock: MonotonicClock | VirtualClock | None = None,
        lease_seconds: float = 2.0,
    ) -> None:
        self.store = store
        self.effects = effects
        self.clock = clock or MonotonicClock()
        self.lease_seconds = lease_seconds
        self.metrics = {
            "claim_new": 0,
            "claim_takeover": 0,
            "wait_in_flight": 0,
            "replay_succeeded": 0,
            "replay_rejected": 0,
            "executed": 0,
            "retryable": 0,
            "rejected": 0,
            "cas_conflict": 0,
        }

    def _time(self, now: float | None) -> float:
        return self.clock.now() if now is None else now

    def claim_request(
        self,
        request: IdempotentRequest,
        owner: str,
        *,
        now: float | None = None,
    ) -> ClaimOutcome:
        current_time = self._time(now)
        fingerprint = request.fingerprint()
        existing = self.store.get(fingerprint)

        if existing is not None and existing.state == RecordState.SUCCEEDED:
            self.metrics["replay_succeeded"] += 1
            return ClaimOutcome(existing, "REPLAY_SUCCEEDED")
        if existing is not None and existing.state == RecordState.REJECTED:
            self.metrics["replay_rejected"] += 1
            return ClaimOutcome(existing, "REPLAY_REJECTED")

        if (
            existing is not None
            and existing.state == RecordState.CLAIMED
            and existing.lease_until > current_time
            and existing.owner != owner
        ):
            self.metrics["wait_in_flight"] += 1
            return ClaimOutcome(existing, "WAIT_IN_FLIGHT")

        if existing is None:
            record = IdempotencyRecord(
                fingerprint=fingerprint,
                state=RecordState.CLAIMED,
                version=1,
                effect_token=request.effect_token(),
                owner=owner,
                fencing_token=1,
                attempts=1,
                created_at=current_time,
                updated_at=current_time,
                lease_until=current_time + self.lease_seconds,
                expires_at=current_time + 24 * 3600,
                migration_epoch=0,
            )
            if not self.store.compare_and_swap(0, record):
                self.metrics["cas_conflict"] += 1
                raise CasConflict(f"create claim lost for {fingerprint}")
            self.metrics["claim_new"] += 1
            return ClaimOutcome(record, "CLAIM_NEW")

        updated = existing.with_version(
            state=RecordState.CLAIMED,
            owner=owner,
            fencing_token=existing.fencing_token + 1,
            attempts=existing.attempts + 1,
            updated_at=current_time,
            lease_until=current_time + self.lease_seconds,
            error_code=None,
        )
        if not self.store.compare_and_swap(existing.version, updated):
            self.metrics["cas_conflict"] += 1
            raise CasConflict(f"lease takeover lost for {fingerprint}")
        self.metrics["claim_takeover"] += 1
        return ClaimOutcome(updated, "TAKEOVER_EXPIRED")

    def complete_success(
        self,
        record: IdempotencyRecord,
        response: ResponseSnapshot,
        *,
        now: float | None = None,
    ) -> IdempotencyRecord:
        current_time = self._time(now)
        updated = record.with_version(
            state=RecordState.SUCCEEDED,
            response_status=response.status,
            response_body=response.body,
            response_headers=dict(response.headers),
            updated_at=current_time,
            lease_until=0.0,
            checksum="",
        )
        if not self.store.compare_and_swap(record.version, updated):
            self.metrics["cas_conflict"] += 1
            raise CasConflict(f"completion CAS lost for {record.fingerprint}")
        return updated

    def mark_rejected(
        self,
        record: IdempotencyRecord,
        rejection: BusinessRejection,
        *,
        now: float | None = None,
    ) -> IdempotencyRecord:
        current_time = self._time(now)
        updated = record.with_version(
            state=RecordState.REJECTED,
            response_status=rejection.status,
            response_body=rejection.body,
            updated_at=current_time,
            lease_until=0.0,
            error_code="BUSINESS_REJECTION",
        )
        if not self.store.compare_and_swap(record.version, updated):
            self.metrics["cas_conflict"] += 1
            raise CasConflict(f"rejection CAS lost for {record.fingerprint}")
        self.metrics["rejected"] += 1
        return updated

    def mark_retryable(
        self,
        record: IdempotencyRecord,
        error_code: str,
        *,
        now: float | None = None,
    ) -> IdempotencyRecord:
        current_time = self._time(now)
        updated = record.with_version(
            state=RecordState.RETRYABLE,
            error_code=error_code,
            updated_at=current_time,
            lease_until=current_time + self.lease_seconds,
        )
        if not self.store.compare_and_swap(record.version, updated):
            self.metrics["cas_conflict"] += 1
            raise CasConflict(f"retryable CAS lost for {record.fingerprint}")
        self.metrics["retryable"] += 1
        return updated

    def handle(
        self,
        request: IdempotentRequest,
        operation: Callable[[], bytes],
        owner: str,
        *,
        now: float | None = None,
        crash_after_effect: bool = False,
        fail_downstream_once: bool = False,
    ) -> HandleResult:
        current_time = self._time(now)
        claim = self.claim_request(request, owner, now=current_time)
        record = claim.record

        if claim.action == "REPLAY_SUCCEEDED":
            response = ResponseSnapshot(
                status=record.response_status or 200,
                body=record.response_body,
                headers=dict(record.response_headers),
                cached=True,
                fingerprint=record.fingerprint,
            )
            return HandleResult("REPLAY_SUCCEEDED", record, response)

        if claim.action == "REPLAY_REJECTED":
            response = ResponseSnapshot(
                status=record.response_status or 409,
                body=record.response_body,
                headers=dict(record.response_headers),
                cached=True,
                fingerprint=record.fingerprint,
            )
            return HandleResult("REPLAY_REJECTED", record, response)

        if claim.action == "WAIT_IN_FLIGHT":
            return HandleResult("WAIT_IN_FLIGHT", record)

        try:
            event = self.effects.apply(
                record.effect_token,
                operation,
                fail_once_for_token=record.effect_token if fail_downstream_once else None,
            )
        except BusinessRejection as rejection:
            rejected = self.mark_rejected(record, rejection, now=current_time)
            return HandleResult("REJECTED", rejected)
        except Exception as exc:  # simulation boundary; production maps error class
            self.mark_retryable(record, type(exc).__name__, now=current_time)
            return HandleResult("RETRYABLE", record)

        if crash_after_effect:
            raise WorkerCrash(
                f"worker {owner} crashed after effect {event.event_id} "
                f"for {record.fingerprint}"
            )

        response = ResponseSnapshot(
            status=200,
            body=event.result_body,
            headers={"Idempotency-Effect-Token": record.effect_token},
            cached=False,
            fingerprint=record.fingerprint,
        )
        completed = self.complete_success(record, response, now=current_time)
        self.metrics["executed"] += 1
        return HandleResult("EXECUTED", completed, response, event)
