"""Client-facing lease handle."""

from __future__ import annotations

from typing import Optional

from .phases import NamespacePhase


class Lease:
    """A held lock. Remembers the backend that granted it so renewal and
    release always target the correct backend even after the namespace flips.
    """

    def __init__(
        self,
        manager,
        namespace: str,
        resource: str,
        lease_id: str,
        fencing_token: int,
        owner: str,
        ttl: float,
        granted_phase: NamespacePhase,
        backend,
    ) -> None:
        self._manager = manager
        self.namespace = namespace
        self.resource = resource
        self.lease_id = lease_id
        self.fencing_token = fencing_token
        self.owner = owner
        self.ttl = ttl
        self.granted_phase = granted_phase
        self._backend = backend
        self._released = False

    @property
    def backend_name(self) -> str:
        return self._backend.name

    def renew(self, ttl: Optional[float] = None) -> bool:
        if self._released:
            return False
        effective_ttl = ttl if ttl is not None else self.ttl
        ok = self._backend.renew(
            self.namespace, self.resource, self.lease_id, effective_ttl
        )
        if ok:
            self.ttl = effective_ttl
        return ok

    def release(self) -> None:
        if self._released:
            return
        self._released = True
        self._manager._release(self)

    def __enter__(self) -> "Lease":
        return self

    def __exit__(self, exc_type, exc, tb) -> None:
        self.release()
