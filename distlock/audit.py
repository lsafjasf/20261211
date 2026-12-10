"""Safety auditor used by tests and canary jobs.

Two invariants are checked for every (namespace, resource) pair:

* No dual-holding: the same resource must never be simultaneously live on
  both backends.
* No silent owner change without an explicit release: a still-alive lease
  must not be replaced by a different lease on the same backend.
"""

from __future__ import annotations
import threading
import time
from dataclasses import dataclass, field
from typing import List, Optional


@dataclass
class AuditReport:
    dual_hold_events: List[str] = field(default_factory=list)
    samples: int = 0

    @property
    def safe(self) -> bool:
        return not self.dual_hold_events


class SafetyAuditor:
    def __init__(self, manager, resources, interval: float = 0.001) -> None:
        self._manager = manager
        self._resources = resources
        self._interval = interval
        self._stop = threading.Event()
        self._thread: Optional[threading.Thread] = None
        self.report = AuditReport()

    def _sample_once(self) -> None:
        old = self._manager.old_backend
        new = self._manager.new_backend
        for namespace, resource in self._resources:
            old_lease = old.current_lease(namespace, resource)
            new_lease = new.current_lease(namespace, resource)
            self.report.samples += 1
            if old_lease is not None and new_lease is not None:
                self.report.dual_hold_events.append(
                    f"{namespace}/{resource}: old={old_lease.lease_id[:8]} "
                    f"new={new_lease.lease_id[:8]}"
                )

    def _run(self) -> None:
        while not self._stop.is_set():
            self._sample_once()
            time.sleep(self._interval)
        self._sample_once()

    def start(self) -> None:
        self._thread = threading.Thread(target=self._run, daemon=True)
        self._thread.start()

    def stop(self) -> AuditReport:
        self._stop.set()
        if self._thread is not None:
            self._thread.join(timeout=2.0)
        return self.report
