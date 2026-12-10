"""Dependency graph serialization loading and consistent validation."""

from .errors import DepGraphError, DocumentParseError, GraphValidationError
from .loader import load_graph, loads, parse_only_text, parse_text
from .model import (
    CYCLE_DETECTED,
    EDGE_LIMIT_EXCEEDED,
    MISSING_NODE,
    GraphReport,
    Issue,
    ParsedGraph,
)
from .validation import validate_parsed

__all__ = [
    "CYCLE_DETECTED",
    "EDGE_LIMIT_EXCEEDED",
    "MISSING_NODE",
    "DepGraphError",
    "DocumentParseError",
    "GraphReport",
    "GraphValidationError",
    "Issue",
    "ParsedGraph",
    "load_graph",
    "loads",
    "parse_only_text",
    "parse_text",
    "validate_parsed",
]

__version__ = "1.0.0"
