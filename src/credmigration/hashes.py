"""Password hashing with support for legacy and modern hash formats.

Legacy format (old credential store): ``sha1$<hex digest>``
Modern format (new credential store):
    ``pbkdf2_sha256$<iterations>$<salt b64>$<hash b64>``

Both formats remain verifiable during the migration window so that a cutover
never invalidates existing credentials.
"""

from __future__ import annotations

import base64
import hashlib
import hmac
import os

LEGACY_SCHEME = "sha1"
MODERN_SCHEME = "pbkdf2_sha256"
DEFAULT_ITERATIONS = 100_000
SALT_BYTES = 16


def _b64encode(raw: bytes) -> str:
    return base64.b64encode(raw).decode("ascii")


def _b64decode(text: str) -> bytes:
    return base64.b64decode(text.encode("ascii"))


def hash_legacy(password: str) -> str:
    """Encode a password using the legacy unsalted SHA-1 scheme."""
    digest = hashlib.sha1(password.encode("utf-8")).hexdigest()
    return f"{LEGACY_SCHEME}${digest}"


def hash_password(password: str, *, iterations: int = DEFAULT_ITERATIONS,
                  salt: bytes | None = None) -> str:
    """Encode a password using the modern salted PBKDF2-SHA256 scheme."""
    if iterations <= 0:
        raise ValueError("iterations must be positive")
    if salt is None:
        salt = os.urandom(SALT_BYTES)
    derived = hashlib.pbkdf2_hmac(
        "sha256", password.encode("utf-8"), salt, iterations
    )
    return (
        f"{MODERN_SCHEME}${iterations}"
        f"${_b64encode(salt)}${_b64encode(derived)}"
    )


def _verify_legacy(password: str, encoded: str) -> bool:
    try:
        _, digest = encoded.split("$", 1)
    except ValueError:
        return False
    candidate = hashlib.sha1(password.encode("utf-8")).hexdigest()
    return hmac.compare_digest(candidate, digest)


def _verify_modern(password: str, encoded: str) -> bool:
    parts = encoded.split("$")
    if len(parts) != 4:
        return False
    scheme, iteration_text, salt_text, digest_text = parts
    if scheme != MODERN_SCHEME:
        return False
    try:
        iterations = int(iteration_text)
        salt = _b64decode(salt_text)
        expected = _b64decode(digest_text)
    except (ValueError, TypeError):
        return False
    if iterations <= 0:
        return False
    candidate = hashlib.pbkdf2_hmac(
        "sha256", password.encode("utf-8"), salt, iterations
    )
    return hmac.compare_digest(candidate, expected)


def verify_password(password: str, encoded: str) -> bool:
    """Verify a password against either the legacy or modern encoded hash."""
    if not encoded:
        return False
    scheme = encoded.split("$", 1)[0]
    if scheme == LEGACY_SCHEME:
        return _verify_legacy(password, encoded)
    if scheme == MODERN_SCHEME:
        return _verify_modern(password, encoded)
    return False


def needs_upgrade(encoded: str) -> bool:
    """Return True when an encoded hash uses the legacy scheme."""
    return encoded.startswith(f"{LEGACY_SCHEME}$")
