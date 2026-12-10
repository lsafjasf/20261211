"""Thread-safe in-memory byte transport for deterministic reference runs."""

from __future__ import annotations

import queue
from dataclasses import dataclass


class TransportTimeout(TimeoutError):
    """No frame arrived before the configured deadline."""


class ByteQueueTransport:
    """A one-directional queue carrying already-encoded JSON bytes."""

    def __init__(self, inbox: queue.Queue[bytes], outbox: queue.Queue[bytes]):
        self._inbox = inbox
        self._outbox = outbox

    def send(self, data: bytes) -> None:
        self._outbox.put(data)

    def receive(self, timeout: float | None = None) -> bytes:
        try:
            return self._inbox.get(timeout=timeout)
        except queue.Empty as exc:
            raise TransportTimeout("timed out waiting for contract frame") from exc

    def qsize(self) -> int:
        return self._inbox.qsize()


@dataclass(frozen=True)
class InMemoryTransportPair:
    """Connected client/server transports with opposite queue directions."""

    client: ByteQueueTransport
    server: ByteQueueTransport

    @classmethod
    def create(cls) -> "InMemoryTransportPair":
        client_to_server: queue.Queue[bytes] = queue.Queue()
        server_to_client: queue.Queue[bytes] = queue.Queue()
        client = ByteQueueTransport(
            inbox=server_to_client,
            outbox=client_to_server,
        )
        server = ByteQueueTransport(
            inbox=client_to_server,
            outbox=server_to_client,
        )
        return cls(client=client, server=server)
