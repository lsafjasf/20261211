from __future__ import annotations

import hashlib
import hmac
import json
from collections import deque
from dataclasses import dataclass, replace

from .models import HandoffManifest, Lease


class QueueHandoffError(Exception):
    """Base class for queue ownership handoff failures."""


class FencedError(QueueHandoffError):
    """A stale owner attempted a mutation after epoch fencing."""


class AckError(QueueHandoffError):
    """An acknowledgment does not match a live delivery lease."""


class ManifestChecksumError(QueueHandoffError):
    """A handoff manifest failed checksum or continuity validation."""


@dataclass(frozen=True)
class AppendResult:
    seq: int
    duplicate: bool


@dataclass(frozen=True)
class AckResult:
    seq: int
    status: str


def canonical_checksum(payload: dict) -> str:
    encoded = json.dumps(
        payload, sort_keys=True, separators=(",", ":"), ensure_ascii=False
    ).encode("utf-8")
    return hashlib.sha256(encoded).hexdigest()


class ShardState:
    """Durable logical state for one queue partition.

    The state intentionally models the ownership-critical subset: log range,
    contiguous acknowledgment cursor, out-of-order ack gaps, active delivery
    leases, requeued records and producer idempotency keys.
    """

    def __init__(
        self,
        queue_name: str,
        shard: int,
        log_start: int,
        log_end: int,
        epoch: int = 1,
    ) -> None:
        self.queue_name = queue_name
        self.shard = shard
        self.log_start = log_start
        self.log_end = log_end
        self.epoch = epoch
        self.next_seq = log_start
        self.ack_cursor = log_start - 1
        self.ack_gaps: set[int] = set()
        self.leases: dict[int, Lease] = {}
        self.requeued: deque[tuple[int, int]] = deque()
        self.producer_dedup: dict[str, int] = {}
        self.sealed = False
        self.fenced = False
        self._token_serial = 0

    @property
    def log_digest(self) -> str:
        return canonical_checksum(
            {
                "queue": self.queue_name,
                "shard": self.shard,
                "start": self.log_start,
                "end": self.log_end,
            }
        )

    def has_ready_records(self) -> bool:
        return bool(self.requeued) or self.next_seq < self.log_end

    def append(
        self,
        producer_key: str | None = None,
        epoch: int | None = None,
    ) -> AppendResult:
        if epoch is not None and epoch != self.epoch:
            raise FencedError(f"epoch {epoch} is not current {self.epoch}")
        if self.fenced:
            raise FencedError("owner is fenced")
        if self.sealed:
            raise FencedError("shard is sealed for handoff")
        if producer_key is not None and producer_key in self.producer_dedup:
            return AppendResult(seq=self.producer_dedup[producer_key], duplicate=True)

        seq = self.log_end
        self.log_end += 1
        if producer_key is not None:
            self.producer_dedup[producer_key] = seq
        return AppendResult(seq=seq, duplicate=False)

    def issue_lease(
        self,
        now_tick: int,
        ttl_ticks: int,
        consumer_id: str,
        epoch: int | None = None,
    ) -> Lease | None:
        if epoch is not None and epoch != self.epoch:
            raise FencedError(f"epoch {epoch} is not current {self.epoch}")
        if self.fenced or self.sealed:
            raise FencedError("owner cannot issue leases during handoff")

        attempt = 1
        if self.requeued:
            seq, attempt = self.requeued.popleft()
        else:
            if self.next_seq >= self.log_end:
                return None
            seq = self.next_seq
            self.next_seq += 1

        self._token_serial += 1
        token = (
            f"{self.queue_name}:{self.shard}:{seq}:"
            f"{self._token_serial}:{attempt}"
        )
        lease = Lease(
            seq=seq,
            token=token,
            consumer_id=consumer_id,
            issued_tick=now_tick,
            expires_tick=now_tick + ttl_ticks,
            attempt=attempt,
        )
        self.leases[seq] = lease
        return lease

    def acknowledge(
        self,
        seq: int,
        token: str,
        epoch: int,
    ) -> AckResult:
        if epoch != self.epoch or self.fenced:
            raise FencedError(
                f"ack epoch {epoch} rejected by owner epoch {self.epoch}"
            )

        lease = self.leases.get(seq)
        if lease is None:
            if seq <= self.ack_cursor or seq in self.ack_gaps:
                return AckResult(seq=seq, status="DUPLICATE")
            raise AckError(f"unknown or expired delivery for seq {seq}")
        if lease.token != token:
            raise AckError(f"stale delivery token for seq {seq}")

        del self.leases[seq]
        self._mark_acked(seq)
        return AckResult(seq=seq, status="ACKED")

    def _mark_acked(self, seq: int) -> None:
        if seq == self.ack_cursor + 1:
            self.ack_cursor += 1
            while self.ack_cursor + 1 in self.ack_gaps:
                self.ack_gaps.remove(self.ack_cursor + 1)
                self.ack_cursor += 1
        elif seq > self.ack_cursor + 1:
            self.ack_gaps.add(seq)
        else:
            raise AckError(f"ack cursor regression at seq {seq}")

    def expire_due_leases(self, now_tick: int) -> list[int]:
        expired: list[int] = []
        for seq, lease in list(self.leases.items()):
            if now_tick >= lease.expires_tick:
                del self.leases[seq]
                self.requeued.append((seq, lease.attempt + 1))
                expired.append(seq)
        return expired

    def seal(self) -> None:
        self.sealed = True

    def fence(self) -> None:
        self.fenced = True

    def export_manifest(self, now_tick: int, new_epoch: int) -> HandoffManifest:
        leases = tuple(
            sorted(self.leases.values(), key=lambda lease: lease.seq)
        )
        manifest = HandoffManifest(
            queue_name=self.queue_name,
            shard=self.shard,
            old_epoch=self.epoch,
            new_epoch=new_epoch,
            log_digest=self.log_digest,
            log_start=self.log_start,
            log_end=self.log_end,
            next_seq=self.next_seq,
            ack_cursor=self.ack_cursor,
            ack_gaps=tuple(sorted(self.ack_gaps)),
            requeued=tuple(self.requeued),
            producer_dedup=tuple(sorted(self.producer_dedup.items())),
            leases=leases,
            created_tick=now_tick,
            checksum="",
        )
        checksum = canonical_checksum(manifest.canonical_payload())
        return replace(manifest, checksum=checksum)

    @staticmethod
    def verify_manifest(manifest: HandoffManifest) -> bool:
        expected = canonical_checksum(manifest.canonical_payload())
        return hmac.compare_digest(expected, manifest.checksum)

    def adopt_manifest(self, manifest: HandoffManifest) -> int:
        if not self.verify_manifest(manifest):
            raise ManifestChecksumError(f"checksum mismatch for shard {manifest.shard}")
        if manifest.queue_name != self.queue_name or manifest.shard != self.shard:
            raise ManifestChecksumError("manifest belongs to another queue shard")
        if manifest.log_start != self.log_start or manifest.log_end != self.log_end:
            raise ManifestChecksumError("log boundary mismatch before adoption")

        lease_seqs: set[int] = set()
        for lease in manifest.leases:
            if not self.log_start <= lease.seq < self.log_end:
                raise ManifestChecksumError("lease seq outside log range")
            if lease.seq in lease_seqs:
                raise ManifestChecksumError("duplicate lease in manifest")
            if lease.seq <= manifest.ack_cursor or lease.seq in manifest.ack_gaps:
                raise ManifestChecksumError("leased seq is already acknowledged")
            lease_seqs.add(lease.seq)

        if manifest.next_seq < manifest.log_start or manifest.next_seq > manifest.log_end:
            raise ManifestChecksumError("next_seq outside log range")

        self.epoch = manifest.new_epoch
        self.next_seq = manifest.next_seq
        self.ack_cursor = manifest.ack_cursor
        self.ack_gaps = set(manifest.ack_gaps)
        self.requeued = deque(manifest.requeued)
        self.producer_dedup = dict(manifest.producer_dedup)
        self.leases = {
            lease.seq: replace(lease, migrated=True)
            for lease in manifest.leases
        }
        self.sealed = False
        self.fenced = False
        return len(self.leases)

    def forward_ack_to(
        self,
        target: "ShardState",
        seq: int,
        token: str,
    ) -> AckResult:
        lease = self.leases.get(seq)
        if lease is None or lease.token != token:
            raise AckError(f"old owner cannot validate late ack for seq {seq}")
        return target.acknowledge(seq, token, target.epoch)


class HandoffCoordinator:
    """Drives the one-shard ownership transfer used by batch controllers."""

    def __init__(self, queue_name: str = "user-feedback-queue") -> None:
        self.queue_name = queue_name

    def seal_batch(self, states: list[ShardState]) -> None:
        for state in states:
            state.seal()

    def transfer_one(
        self,
        old_state: ShardState,
        new_state: ShardState,
        now_tick: int,
    ) -> tuple[HandoffManifest, int]:
        manifest = old_state.export_manifest(now_tick, old_state.epoch + 1)
        migrated = new_state.adopt_manifest(manifest)
        old_state.fence()
        return manifest, migrated

    def transfer_batch(
        self,
        old_states: list[ShardState],
        new_states: list[ShardState],
        now_tick: int,
    ) -> list[tuple[HandoffManifest, int]]:
        if len(old_states) != len(new_states):
            raise ValueError("old and new shard lists must match")
        return [
            self.transfer_one(old_state, new_state, now_tick)
            for old_state, new_state in zip(old_states, new_states)
        ]

    def forward_late_ack(
        self,
        old_state: ShardState,
        new_state: ShardState,
        seq: int,
        token: str,
    ) -> AckResult:
        return old_state.forward_ack_to(new_state, seq, token)
