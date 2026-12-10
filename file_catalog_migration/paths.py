"""Lexical path rules shared by both catalog generations.

The rules operate on strings only (no filesystem access) so they are
deterministic, cheap enough to run on every write, and identical on the
old and new catalog. Every stored row is derived from one canonical path,
which makes path-mismatch verification a pure projection check.
"""

from __future__ import annotations

import posixpath


class InvalidPath(ValueError):
    """Raised when a path cannot be stored in the catalog."""


def canonicalize(path: str) -> str:
    """Return the lexical canonical form of an absolute POSIX path.

    Relative paths, NUL bytes and traversal segments are rejected. The
    root directory is the only path that does not end in a file name.
    """

    if not isinstance(path, str) or not path:
        raise InvalidPath("path must be a non-empty string")
    if "\x00" in path:
        raise InvalidPath("path must not contain NUL bytes")
    if not path.startswith("/"):
        raise InvalidPath(f"path must be absolute: {path!r}")

    raw_parts = [part for part in path.split("/") if part not in ("", ".")]
    if any(part == ".." for part in raw_parts):
        raise InvalidPath(f"path must not contain traversal segments: {path!r}")

    normalized = posixpath.normpath(path)
    if normalized == "/":
        return "/"
    parts = normalized.split("/")
    if any(part in ("", ".", "..") for part in parts[1:]):
        raise InvalidPath(f"path contains empty or traversal segments: {path!r}")
    return normalized


def split_path(canonical_path: str) -> tuple[str, str]:
    """Split ``/a/b/c.dat`` into ``('/a/b', 'c.dat')``.

    A file directly under the root projects onto the root parent ``/``.
    """

    path = canonicalize(canonical_path)
    if path == "/":
        raise InvalidPath("root directory has no name component")
    parent, name = posixpath.split(path)
    if not name or "/" in name:
        raise InvalidPath(f"invalid name component in {path!r}")
    return parent, name


def join_path(parent_path: str, name: str) -> str:
    """Inverse of :func:`split_path` with the root special case."""

    if not name or "/" in name or name in (".", ".."):
        raise InvalidPath(f"invalid name: {name!r}")
    parent = canonicalize(parent_path)
    if parent == "/":
        return "/" + name
    return parent + "/" + name


def validate_projection(canonical_path: str, parent_path: str, name: str) -> None:
    """Assert the stored parent/name columns reconstruct the canonical path."""

    path = canonicalize(canonical_path)
    expected_parent, expected_name = split_path(path)
    if parent_path != expected_parent or name != expected_name:
        raise InvalidPath(
            "stored projection does not match canonical path: "
            f"{canonical_path!r} vs ({parent_path!r}, {name!r})"
        )
    if join_path(parent_path, name) != path:
        raise InvalidPath("projection round-trip failed")
