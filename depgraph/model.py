"""Data structures shared by parsing, validation, and the CLI."""

from __future__ import annotations

from dataclasses import asdict, dataclass, field
from typing import Any


MISSING_NODE = "MISSING_NODE"
CYCLE_DETECTED = "CYCLE_DETECTED"
EDGE_LIMIT_EXCEEDED = "EDGE_LIMIT_EXCEEDED"
MALFORMED_DOCUMENT = "MALFORMED_DOCUMENT"


@dataclass(frozen=True, slots=True)
class Issue:
    """One stable diagnostic occurrence."""

    code: str
    message: str
    nodes: tuple[str, ...] = ()
    edge_index: int | None = None
    actual_edges: int | None = None
    limit: int | None = None

    def to_dict(self) -> dict[str, Any]:
        data = asdict(self)
        data["nodes"] = list(self.nodes)
        return data


@dataclass(slots=True)
class ParsedGraph:
    """Normalized serialization before semantic validation."""

    source_format: str
    declared_nodes: list[str]
    edges: list[tuple[str, str]]
    document_edge_limit: int | None
    raw: Any = None
    node_index: dict[str, int] = field(default_factory=dict)
    adjacency: list[list[int]] = field(default_factory=list)
    indegree: list[int] = field(default_factory=list)
    missing_observations: list[tuple[int, tuple[str, ...]]] = field(default_factory=list)


@dataclass(slots=True)
class GraphReport:
    """Consistent validation result for every supported serialization shape."""

    ok: bool
    issues: list[Issue] = field(default_factory=list)
    cycle_members: list[list[str]] = field(default_factory=list)
    missing_nodes: list[str] = field(default_factory=list)
    edge_limit_detected: bool = False
    node_count: int = 0
    declared_node_count: int = 0
    edge_count: int = 0
    document_edge_limit: int | None = None
    effective_edge_limit: int | None = None
    source_format: str = "unknown"

    @property
    def codes(self) -> list[str]:
        return [issue.code for issue in self.issues]

    @property
    def valid(self) -> bool:
        return self.ok

    def to_dict(self) -> dict[str, Any]:
        return {
            "ok": self.ok,
            "valid": self.ok,
            "codes": self.codes,
            "issues": [issue.to_dict() for issue in self.issues],
            "cycle_members": [list(members) for members in self.cycle_members],
            "missing_nodes": list(self.missing_nodes),
            "edge_limit_detected": self.edge_limit_detected,
            "node_count": self.node_count,
            "declared_node_count": self.declared_node_count,
            "edge_count": self.edge_count,
            "document_edge_limit": self.document_edge_limit,
            "effective_edge_limit": self.effective_edge_limit,
            "source_format": self.source_format,
        }
