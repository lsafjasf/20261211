"""Dual-version payload contract negotiation and pinned record codecs."""

from .coexistence import CoexistenceWindow
from .protocol import (
    V1,
    V2,
    SCHEMAS,
    ContractRecord,
    Frame,
    NegotiationError,
    SchemaViolation,
    canonical_json,
    decode_message,
    encode_frame,
    negotiate_versions,
    record_to_wire,
    wire_to_record,
)
from .session import NegotiationEndpoint, NegotiationResult
from .transport import ByteQueueTransport, InMemoryTransportPair
from .workload import WorkloadConfig, WorkloadReport, run_workload

__all__ = [
    "V1",
    "V2",
    "SCHEMAS",
    "CoexistenceWindow",
    "ContractRecord",
    "Frame",
    "NegotiationEndpoint",
    "NegotiationError",
    "NegotiationResult",
    "ByteQueueTransport",
    "InMemoryTransportPair",
    "SchemaViolation",
    "WorkloadConfig",
    "WorkloadReport",
    "canonical_json",
    "decode_message",
    "encode_frame",
    "negotiate_versions",
    "record_to_wire",
    "run_workload",
    "wire_to_record",
]

__version__ = "1.0.0"
