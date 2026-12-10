"""Concurrent-safe negotiation handshake and version-pinned session endpoint."""

from __future__ import annotations

import json
import time
import uuid
from dataclasses import dataclass
from typing import Any, Callable

from .protocol import (
    PROTOCOL_NAME,
    Frame,
    NegotiationError,
    canonical_json,
    decode_message,
    negotiate_versions,
)
from .transport import ByteQueueTransport

Clock = Callable[[], float]


@dataclass(frozen=True)
class PeerProfile:
    name: str
    supported_versions: tuple[int, ...]

    def __post_init__(self) -> None:
        if not self.name:
            raise ValueError("peer profile name is required")
        if not self.supported_versions:
            raise ValueError("peer must support at least one contract version")
        if len(set(self.supported_versions)) != len(self.supported_versions):
            raise ValueError("supported versions must not contain duplicates")


@dataclass(frozen=True)
class NegotiationResult:
    session_id: str
    version: int
    initiator: PeerProfile
    responder: PeerProfile
    duration_seconds: float

    def as_dict(self) -> dict[str, Any]:
        return {
            "session_id": self.session_id,
            "negotiated_version": self.version,
            "initiator": self.initiator.name,
            "initiator_versions": list(self.initiator.supported_versions),
            "responder": self.responder.name,
            "responder_versions": list(self.responder.supported_versions),
            "duration_seconds": round(self.duration_seconds, 6),
        }


class NegotiationEndpoint:
    """One endpoint of a dedicated in-memory duplex link.

    A successful handshake produces an immutable ``NegotiationResult``.  Every
    later record is decoded with that result's version and session id, so a
    session cannot silently mix V1 and V2 interpretations.
    """

    def __init__(
        self,
        transport: ByteQueueTransport,
        profile: PeerProfile,
        *,
        timeout_seconds: float = 10.0,
        clock: Clock = time.perf_counter,
    ) -> None:
        self.transport = transport
        self.profile = profile
        self.timeout_seconds = timeout_seconds
        self._clock = clock
        self.negotiation: NegotiationResult | None = None

    def _send_json(self, message: dict[str, Any]) -> None:
        self.transport.send(canonical_json(message))

    def _receive_json(self) -> dict[str, Any]:
        raw = self.transport.receive(self.timeout_seconds)
        try:
            message = json.loads(raw.decode("utf-8"))
        except (UnicodeDecodeError, json.JSONDecodeError) as exc:
            raise NegotiationError(f"invalid negotiation message: {exc}") from exc
        if not isinstance(message, dict):
            raise NegotiationError("negotiation message must be an object")
        return message

    def negotiate_as_initiator(
        self,
        session_id: str | None = None,
    ) -> NegotiationResult:
        started = self._clock()
        session_id = session_id or uuid.uuid4().hex
        hello = {
            "type": "hello",
            "protocol": PROTOCOL_NAME,
            "session_id": session_id,
            "offered_versions": list(self.profile.supported_versions),
        }
        self._send_json(hello)

        accept = self._receive_json()
        if accept.get("type") != "accept":
            raise NegotiationError(f"expected accept, got {accept.get('type')!r}")
        if accept.get("protocol") != PROTOCOL_NAME:
            raise NegotiationError("accept uses an unknown protocol")
        if accept.get("session_id") != session_id:
            raise NegotiationError("accept session id does not match hello")

        try:
            chosen = int(accept["negotiated_version"])
            responder_versions = tuple(accept.get("responder_versions", (chosen,)))
        except (KeyError, TypeError, ValueError) as exc:
            raise NegotiationError("accept is missing a valid negotiated version") from exc

        expected = negotiate_versions(self.profile.supported_versions, responder_versions)
        if chosen != expected or chosen not in self.profile.supported_versions:
            raise NegotiationError(
                f"accept version {chosen} is not the valid negotiation result {expected}"
            )

        result = NegotiationResult(
            session_id=session_id,
            version=chosen,
            initiator=self.profile,
            responder=PeerProfile(
                name=f"{self.profile.name}-peer",
                supported_versions=responder_versions,
            ),
            duration_seconds=self._clock() - started,
        )
        self.negotiation = result
        return result

    def negotiate_as_responder(self) -> NegotiationResult:
        started = self._clock()
        hello = self._receive_json()
        if hello.get("type") != "hello":
            raise NegotiationError(f"expected hello, got {hello.get('type')!r}")
        if hello.get("protocol") != PROTOCOL_NAME:
            raise NegotiationError("hello uses an unknown protocol")
        session_id = hello.get("session_id")
        offered = hello.get("offered_versions")
        if not isinstance(session_id, str) or not session_id:
            raise NegotiationError("hello is missing session_id")
        if not isinstance(offered, list) or not offered:
            raise NegotiationError("hello is missing offered versions")

        offered_versions = tuple(int(version) for version in offered)
        chosen = negotiate_versions(offered_versions, self.profile.supported_versions)
        accept = {
            "type": "accept",
            "protocol": PROTOCOL_NAME,
            "session_id": session_id,
            "negotiated_version": chosen,
            "responder_versions": list(self.profile.supported_versions),
        }
        self._send_json(accept)

        result = NegotiationResult(
            session_id=session_id,
            version=chosen,
            initiator=PeerProfile(
                name=f"{self.profile.name}-peer",
                supported_versions=offered_versions,
            ),
            responder=self.profile,
            duration_seconds=self._clock() - started,
        )
        self.negotiation = result
        return result

    def send_frame(self, frame: Frame) -> None:
        if self.negotiation is None:
            raise NegotiationError("cannot send a record before negotiation")
        if frame.session_id != self.negotiation.session_id:
            raise NegotiationError("frame session is not the negotiated session")
        if frame.contract_version != self.negotiation.version:
            raise NegotiationError("frame version is not the negotiated version")
        self.transport.send(frame.encode())

    def receive_message(self, timeout_seconds: float | None = None):
        if self.negotiation is None:
            raise NegotiationError("cannot receive a record before negotiation")
        raw = self.transport.receive(timeout_seconds or self.timeout_seconds)
        return decode_message(
            raw,
            expected_version=self.negotiation.version,
            expected_session_id=self.negotiation.session_id,
        )
