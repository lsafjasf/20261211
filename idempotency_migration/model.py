from __future__ import annotations

import hashlib
import json
from dataclasses import dataclass, field, replace
from enum import Enum
from typing import Any, Mapping


class RecordState(str, Enum):
    """Lifecycle states for one immutable request fingerprint."""

    CLAIMED = "CLAIMED"
    RETRYABLE = "RETRYABLE"
    SUCCEEDED = "SUCCEEDED"
    REJECTED = "REJECTED"


def canonical_json(value: Any) -> bytes:
    """Deterministic JSON encoding used by the request fingerprint."""

    return json.dumps(
        value,
        sort_keys=True,
        separators=(",", ":"),
        ensure_ascii=False,
        allow_nan=False,
    ).encode("utf-8")


def normalize_path(path: str) -> str:
    """Normalize the few path variants that must not change the fingerprint."""

    if not path:
        return "/"
    normalized = path.split("?", 1)[0]
    while "//" in normalized:
        normalized = normalized.replace("//", "/")
    if len(normalized) > 1 and normalized.endswith("/"):
        normalized = normalized[:-1]
    return normalized or "/"


@dataclass(frozen=True)
class IdempotentRequest:
    """A canonical request identity.

    The fingerprint is the only dedup identity carried across clusters. It must
    not depend on cluster name, local key prefix, or migration epoch.
    """

    tenant_id: str
    scope: str
    method: str
    path: str
    body: bytes = b""
    idempotency_key: str = ""
    query: Mapping[str, str] = field(default_factory=dict)
    semantic_headers: Mapping[str, str] = field(default_factory=dict)
    api_version: str = "v1"

    def fingerprint(self) -> str:
        material = {
            "fingerprint_version": 1,
            "tenant_id": self.tenant_id,
            "scope": self.scope,
            "api_version": self.api_version,
            "method": self.method.upper(),
            "path": normalize_path(self.path),
            "query": dict(sorted(self.query.items())),
            "semantic_headers": {
                key.lower(): value
                for key, value in sorted(self.semantic_headers.items())
            },
            "idempotency_key": self.idempotency_key,
            "body_sha256": hashlib.sha256(self.body).hexdigest(),
        }
        digest = hashlib.sha256(canonical_json(material)).hexdigest()
        return f"fp_{digest}"

    def effect_token(self) -> str:
        """Stable downstream idempotency token.

        Attempt numbers and worker IDs are deliberately excluded. Lease takeover
        and migration retries must reuse this same token.
        """

        return f"eff_{self.fingerprint()}"


@dataclass
class IdempotencyRecord:
    fingerprint: str
    state: RecordState
    version: int
    effect_token: str
    owner: str | None = None
    fencing_token: int = 0
    attempts: int = 0
    created_at: float = 0.0
    updated_at: float = 0.0
    lease_until: float = 0.0
    expires_at: float = 0.0
    migration_epoch: int = 0
    response_status: int | None = None
    response_body: bytes = b""
    response_headers: dict[str, str] = field(default_factory=dict)
    error_code: str | None = None
    checksum: str = ""

    def terminal(self) -> bool:
        return self.state in (RecordState.SUCCEEDED, RecordState.REJECTED)

    def with_version(self, **changes: Any) -> "IdempotencyRecord":
        changes["version"] = self.version + 1
        return replace(self, **changes)


@dataclass(frozen=True)
class ResponseSnapshot:
    status: int
    body: bytes = b""
    headers: dict[str, str] = field(default_factory=dict)
    cached: bool = False
    fingerprint: str = ""


def record_checksum(record: IdempotencyRecord) -> str:
    digest = hashlib.sha256()
    digest.update(record.fingerprint.encode("utf-8"))
    digest.update(str(record.version).encode("ascii"))
    digest.update(record.state.value.encode("ascii"))
    digest.update(record.effect_token.encode("utf-8"))
    digest.update(str(record.response_status or 0).encode("ascii"))
    digest.update(hashlib.sha256(record.response_body).digest())
    return digest.hexdigest()
