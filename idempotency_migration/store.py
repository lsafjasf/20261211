from __future__ import annotations

import hashlib
import json
from dataclasses import dataclass

from .model import IdempotencyRecord, record_checksum


METADATA_BYTES_PER_RECORD = 160


def compact_record_bytes(record: IdempotencyRecord) -> int:
    """Conservative encoded size for capacity accounting."""

    header_bytes = len(record.fingerprint) + len(record.effect_token)
    owner_bytes = len(record.owner or "")
    header_bytes += len(
        json.dumps(record.response_headers, sort_keys=True, separators=(",", ":"))
    )
    return (
        METADATA_BYTES_PER_RECORD
        + header_bytes
        + owner_bytes
        + len(record.response_body)
        + len(record.error_code or "")
    )


@dataclass
class ClusterStore:
    """In-memory equivalent of one sharded idempotency KV cluster.

    Production code replaces this with Redis/Valkey, CockroachDB, ScyllaDB,
    etc. The migration and state-machine logic only needs get/CAS/upsert and
    a deterministic checksum.
    """

    name: str
    records: dict[str, IdempotencyRecord]
    read_count: int = 0
    write_count: int = 0
    cas_failure_count: int = 0

    def __init__(self, name: str) -> None:
        self.name = name
        self.records = {}
        self.read_count = 0
        self.write_count = 0
        self.cas_failure_count = 0

    def get(self, fingerprint: str) -> IdempotencyRecord | None:
        self.read_count += 1
        return self.records.get(fingerprint)

    def upsert(self, record: IdempotencyRecord) -> None:
        """Idempotent bulk/CDC write; versions and checksums are preserved."""

        record.checksum = record_checksum(record)
        self.records[record.fingerprint] = record
        self.write_count += 1

    def compare_and_swap(
        self,
        expected_version: int,
        updated: IdempotencyRecord,
    ) -> bool:
        current = self.records.get(updated.fingerprint)
        if expected_version == 0:
            if current is not None:
                self.cas_failure_count += 1
                return False
        elif current is None or current.version != expected_version:
            self.cas_failure_count += 1
            return False
        updated.checksum = record_checksum(updated)
        self.records[updated.fingerprint] = updated
        self.write_count += 1
        return True

    def checksum(self) -> str:
        digest = hashlib.sha256()
        for fingerprint in sorted(self.records):
            record = self.records[fingerprint]
            digest.update(fingerprint.encode("utf-8"))
            digest.update(b"\0")
            digest.update(record_checksum(record).encode("ascii"))
            digest.update(b"\n")
        return digest.hexdigest()

    def logical_bytes(self, payload_bytes_per_key: int | None = None) -> int:
        if payload_bytes_per_key is None:
            return sum(compact_record_bytes(record) for record in self.records.values())
        return len(self.records) * payload_bytes_per_key

    def __len__(self) -> int:
        return len(self.records)
