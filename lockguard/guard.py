from __future__ import annotations

import threading
from dataclasses import dataclass
from typing import Any

from .detector import ContentionDetector, DetectorConfig
from .isolation import IsolationConfig, IsolationController
from .model import Detection, PathObservation


@dataclass(slots=True)
class LockGuardConfig:
    detector: DetectorConfig | None = None
    isolation: IsolationConfig | None = None
    lock_name: str = "lock:inventory"


class LockGuard:
    """Single wiring point for a service's black-box lock guard.

    Request path::

        admission = guard.before_request(path, now_ms)
        if admission.delay_ms:
            sleep(admission.delay_ms / 1000)
        with service_lock:
            ...
        guard.record(PathObservation.create(...))

    A periodic monitor calls :meth:`evaluate` at the configured evaluation
    cadence.  The deterministic simulator uses the same detector and controller
    classes, so campaign results exercise the production core.
    """

    def __init__(self, config: LockGuardConfig | None = None) -> None:
        self.config = config or LockGuardConfig()
        self.detector = ContentionDetector(
            self.config.detector or DetectorConfig(),
            lock=self.config.lock_name,
        )
        self.controller = IsolationController(
            self.config.isolation or IsolationConfig()
        )
        self._lock = threading.RLock()

    def record(self, observation: PathObservation) -> None:
        with self._lock:
            self.detector.observe(observation)

    def before_request(self, path: str, now_ms: float):
        with self._lock:
            return self.controller.admit(path, now_ms)

    def evaluate(self, now_ms: float) -> list[Detection]:
        with self._lock:
            detections = self.detector.evaluate(now_ms)
            for detection in detections:
                self.controller.activate(
                    detection.path,
                    now_ms,
                    score=detection.score,
                    reason=detection.reason,
                )
            return detections

    def release(self, path: str, now_ms: float, reason: str = "operator_release") -> bool:
        with self._lock:
            self.detector.release_root(path)
            return self.controller.release(path, now_ms, reason=reason)

    def snapshot(self, now_ms: float) -> dict[str, Any]:
        with self._lock:
            return {
                "active_paths": self.controller.active_paths(now_ms),
                "detections": [item.to_dict() for item in self.detector.detections],
                "controller": self.controller.snapshot(now_ms),
            }
