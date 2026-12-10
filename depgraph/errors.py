"""Errors raised by the dependency graph loader."""

from __future__ import annotations

from typing import TYPE_CHECKING, Any

if TYPE_CHECKING:
    from .model import GraphReport


class DepGraphError(Exception):
    """Base class for dependency graph failures."""


class DocumentParseError(DepGraphError):
    """The serialized document is not valid JSON or has an unsupported shape."""

    def __init__(self, message: str, *, line: int | None = None, column: int | None = None) -> None:
        super().__init__(message)
        self.line = line
        self.column = column


class GraphValidationError(DepGraphError):
    """A semantic validation failed when strict loading was requested."""

    def __init__(self, message: str, report: "GraphReport | None" = None) -> None:
        super().__init__(message)
        self.report = report


def error_payload(error: BaseException) -> dict[str, Any]:
    if isinstance(error, DocumentParseError):
        return {
            "code": "MALFORMED_DOCUMENT",
            "message": str(error),
            "line": error.line,
            "column": error.column,
        }
    return {"code": "LOAD_ERROR", "message": str(error)}
