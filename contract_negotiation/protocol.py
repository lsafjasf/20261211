"""Versioned payload contracts, strict decoding, and version-pinned frames.

The reference contract has two wire versions.  V2 adds one required ``region``
field while retaining every V1 field and type.  Decoders are deliberately
strict: they never coerce strings to numbers, truncate floats to integers, or
collapse unknown keys.  A record is always decoded with exactly one negotiated
version.
"""

from __future__ import annotations

import json
from dataclasses import dataclass, field
from typing import Any, Mapping, Sequence

PROTOCOL_NAME = "dual-version-payload-contract"
V1 = 1
V2 = 2
KNOWN_VERSIONS: tuple[int, ...] = (V1, V2)


class ContractError(Exception):
    """Base class for contract, framing, and negotiation failures."""


class NegotiationError(ContractError):
    """No mutually supported contract version exists."""


class FrameError(ContractError):
    """An envelope is malformed or not bound to the negotiated session."""


class SchemaViolation(ContractError):
    """A record violates the schema for its pinned contract version."""


class MissingFieldError(SchemaViolation):
    """A required field is absent."""


class TypeDowngradeError(SchemaViolation):
    """A value uses a narrower or incompatible JSON type."""


@dataclass(frozen=True)
class FieldSpec:
    name: str
    value_type: str
    required: bool = True
    minimum: int | float | None = None
    max_length: int | None = None
    enum: tuple[str, ...] | None = None


V1_FIELDS: tuple[FieldSpec, ...] = (
    FieldSpec("record_id", "string", max_length=64),
    FieldSpec(
        "event_type",
        "string",
        enum=("order.created", "payment.captured", "shipment.dispatched"),
    ),
    FieldSpec("sequence", "integer", minimum=0),
    FieldSpec("amount_minor", "integer", minimum=0),
    FieldSpec("currency", "string", max_length=3),
    FieldSpec("occurred_at", "string", max_length=32),
    FieldSpec("tags", "string_array", required=False),
)

# V2 is additive at the semantic level: all V1 fields keep their names and
# exact types.  ``region`` is required only by V2-negotiated sessions.
V2_FIELDS: tuple[FieldSpec, ...] = V1_FIELDS + (
    FieldSpec("region", "string", max_length=16),
)

SCHEMAS: Mapping[int, tuple[FieldSpec, ...]] = {
    V1: V1_FIELDS,
    V2: V2_FIELDS,
}
KNOWN_FIELDS: Mapping[int, frozenset[str]] = {
    version: frozenset(spec.name for spec in fields)
    for version, fields in SCHEMAS.items()
}


@dataclass(frozen=True)
class ContractRecord:
    """A decoded business record bound to one contract version."""

    record_id: str
    event_type: str
    sequence: int
    amount_minor: int
    currency: str
    occurred_at: str
    contract_version: int
    tags: tuple[str, ...] = ()
    region: str | None = None
    extensions: Mapping[str, Any] = field(default_factory=dict)


@dataclass(frozen=True)
class Frame:
    """One version-pinned wire envelope."""

    session_id: str
    contract_version: int
    sequence: int
    record: Mapping[str, Any]

    def to_dict(self) -> dict[str, Any]:
        return {
            "protocol": PROTOCOL_NAME,
            "session_id": self.session_id,
            "contract_version": self.contract_version,
            "sequence": self.sequence,
            "record": dict(self.record),
        }

    def encode(self) -> bytes:
        return canonical_json(self.to_dict())


@dataclass(frozen=True)
class DecodedMessage:
    frame: Frame
    record: ContractRecord

    @property
    def negotiated_version(self) -> int:
        return self.record.contract_version


def canonical_json(value: Any) -> bytes:
    """Encode JSON deterministically so byte-level round trips are auditable."""

    return json.dumps(
        value,
        ensure_ascii=False,
        separators=(",", ":"),
        sort_keys=True,
    ).encode("utf-8")


def negotiate_versions(
    offered_versions: Sequence[int],
    supported_versions: Sequence[int],
) -> int:
    """Select the first offered version supported by the responder.

    Callers pass preference-ordered offers.  The result is always the highest
    mutually supported version when offers are descending.  An empty
    intersection is a negotiation failure rather than a silent fallback.
    """

    supported = frozenset(supported_versions)
    for version in offered_versions:
        if version in supported:
            if version not in KNOWN_VERSIONS:
                raise NegotiationError(f"unknown contract version: {version}")
            return version
    raise NegotiationError(
        "no common payload contract version: "
        f"offers={list(offered_versions)!r} supported={list(supported_versions)!r}"
    )


def _validate_value(field_spec: FieldSpec, value: Any) -> None:
    kind = field_spec.value_type
    if kind == "string":
        if not isinstance(value, str):
            raise TypeDowngradeError(
                f"field {field_spec.name!r} must be string, got {type(value).__name__}"
            )
        if field_spec.max_length is not None and len(value) > field_spec.max_length:
            raise SchemaViolation(
                f"field {field_spec.name!r} exceeds max_length={field_spec.max_length}"
            )
    elif kind == "integer":
        # bool is a subclass of int in Python but is not an integer contract.
        if isinstance(value, bool) or not isinstance(value, int):
            raise TypeDowngradeError(
                f"field {field_spec.name!r} must be integer, got {type(value).__name__}"
            )
        if field_spec.minimum is not None and value < field_spec.minimum:
            raise SchemaViolation(
                f"field {field_spec.name!r} is below minimum={field_spec.minimum}"
            )
    elif kind == "string_array":
        if not isinstance(value, list) or any(not isinstance(item, str) for item in value):
            raise TypeDowngradeError(
                f"field {field_spec.name!r} must be an array of strings"
            )
    else:  # pragma: no cover - exhaustive schema type guard
        raise SchemaViolation(f"unsupported field type {kind!r}")

    if field_spec.enum is not None and value not in field_spec.enum:
        raise SchemaViolation(
            f"field {field_spec.name!r} has unsupported enum value {value!r}"
        )


def _validate_record(record: ContractRecord) -> None:
    if record.contract_version not in SCHEMAS:
        raise UnknownContractVersion(record.contract_version)
    values = {
        "record_id": record.record_id,
        "event_type": record.event_type,
        "sequence": record.sequence,
        "amount_minor": record.amount_minor,
        "currency": record.currency,
        "occurred_at": record.occurred_at,
        "tags": list(record.tags),
        "region": record.region,
    }
    for field_spec in SCHEMAS[record.contract_version]:
        value = values[field_spec.name]
        if value is None:
            if field_spec.required:
                raise MissingFieldError(
                    f"required field {field_spec.name!r} is missing"
                )
            continue
        _validate_value(field_spec, value)


class UnknownContractVersion(SchemaViolation):
    """A record or envelope names a contract version this build does not know."""


def record_to_wire(record: ContractRecord) -> dict[str, Any]:
    """Encode a typed record using its own immutable contract version."""

    _validate_record(record)
    wire: dict[str, Any] = {}
    for field_spec in SCHEMAS[record.contract_version]:
        value = getattr(record, field_spec.name)
        if field_spec.name == "tags":
            value = list(record.tags)
        if value is not None or field_spec.required:
            wire[field_spec.name] = value

    known = KNOWN_FIELDS[record.contract_version]
    for key, value in record.extensions.items():
        if key in known:
            raise ContractError(
                f"extension key {key!r} conflicts with a known {record.contract_version} field"
            )
        if not isinstance(key, str):
            raise ContractError("extension keys must be strings")
        wire[key] = value
    return wire


def wire_to_record(wire: Mapping[str, Any], version: int) -> ContractRecord:
    """Decode one wire record exclusively under ``version``.

    Keys outside that version's schema are retained as extensions.  They are
    never mapped onto fields from another version or silently discarded.
    """

    if version not in SCHEMAS:
        raise UnknownContractVersion(version)
    if not isinstance(wire, Mapping):
        raise SchemaViolation("record payload must be a JSON object")

    fields = SCHEMAS[version]
    values: dict[str, Any] = {}
    for field_spec in fields:
        if field_spec.name not in wire:
            if field_spec.required:
                raise MissingFieldError(
                    f"missing required {version=} field {field_spec.name!r}"
                )
            values[field_spec.name] = () if field_spec.value_type == "string_array" else None
            continue
        value = wire[field_spec.name]
        _validate_value(field_spec, value)
        values[field_spec.name] = tuple(value) if field_spec.value_type == "string_array" else value

    known = KNOWN_FIELDS[version]
    extensions = {
        str(key): value for key, value in wire.items() if key not in known
    }
    return ContractRecord(
        record_id=values["record_id"],
        event_type=values["event_type"],
        sequence=values["sequence"],
        amount_minor=values["amount_minor"],
        currency=values["currency"],
        occurred_at=values["occurred_at"],
        contract_version=version,
        tags=values["tags"],
        region=values.get("region"),
        extensions=extensions,
    )


def frame_from_record(
    session_id: str,
    sequence: int,
    record: ContractRecord,
) -> Frame:
    if isinstance(sequence, bool) or not isinstance(sequence, int) or sequence < 0:
        raise FrameError("frame sequence must be a non-negative integer")
    if not session_id or not isinstance(session_id, str):
        raise FrameError("session_id must be a non-empty string")
    return Frame(
        session_id=session_id,
        contract_version=record.contract_version,
        sequence=sequence,
        record=record_to_wire(record),
    )


def decode_message(
    raw: bytes | str | Mapping[str, Any],
    *,
    expected_version: int | None = None,
    expected_session_id: str | None = None,
) -> DecodedMessage:
    """Decode and pin an envelope to the session's negotiated version."""

    if isinstance(raw, Mapping):
        envelope = dict(raw)
    else:
        try:
            text = raw.decode("utf-8") if isinstance(raw, bytes) else raw
            envelope = json.loads(text)
        except (UnicodeDecodeError, json.JSONDecodeError) as exc:
            raise FrameError(f"invalid JSON frame: {exc}") from exc

    if not isinstance(envelope, dict):
        raise FrameError("frame envelope must be a JSON object")
    if envelope.get("protocol") != PROTOCOL_NAME:
        raise FrameError("unexpected protocol name")

    session_id = envelope.get("session_id")
    version = envelope.get("contract_version")
    sequence = envelope.get("sequence")
    record_wire = envelope.get("record")

    if not isinstance(session_id, str) or not session_id:
        raise FrameError("frame is missing session_id")
    if isinstance(version, bool) or not isinstance(version, int):
        raise FrameError("frame contract_version must be an integer")
    if version not in KNOWN_VERSIONS:
        raise UnknownContractVersion(version)
    if isinstance(sequence, bool) or not isinstance(sequence, int) or sequence < 0:
        raise FrameError("frame sequence must be a non-negative integer")
    if not isinstance(record_wire, Mapping):
        raise FrameError("frame record must be a JSON object")
    if expected_session_id is not None and session_id != expected_session_id:
        raise FrameError(
            f"session pinning failed: expected {expected_session_id!r}, got {session_id!r}"
        )
    if expected_version is not None and version != expected_version:
        raise FrameError(
            "record version does not match the negotiated session version: "
            f"expected {expected_version}, got {version}"
        )

    record = wire_to_record(record_wire, version)
    frame = Frame(
        session_id=session_id,
        contract_version=version,
        sequence=sequence,
        record=dict(record_wire),
    )
    return DecodedMessage(frame=frame, record=record)


def encode_frame(frame: Frame) -> bytes:
    return frame.encode()
