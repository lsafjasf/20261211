from __future__ import annotations

import heapq
from dataclasses import dataclass, field
from typing import Any

from lockguard import ContentionDetector, DetectorConfig, IsolationConfig, IsolationController
from lockguard.model import PathObservation

from .traffic import RequestSpec, ScenarioPlan, build_requests


@dataclass(slots=True)
class RequestResult:
    request_id: str
    path: str
    arrival_ms: float
    controller_delay_ms: float
    scheduled_at_ms: float
    acquired_at_ms: float
    release_at_ms: float
    completion_ms: float
    hold_ms: float
    work_ms: float
    latency_ms: float
    lock_wait_ms: float
    isolated: bool
    long_hold: bool
    episode_id: int

    def to_dict(self) -> dict[str, Any]:
        return {
            "request_id": self.request_id,
            "path": self.path,
            "arrival_ms": round(self.arrival_ms, 2),
            "controller_delay_ms": round(self.controller_delay_ms, 2),
            "scheduled_at_ms": round(self.scheduled_at_ms, 2),
            "acquired_at_ms": round(self.acquired_at_ms, 2),
            "release_at_ms": round(self.release_at_ms, 2),
            "completion_ms": round(self.completion_ms, 2),
            "hold_ms": round(self.hold_ms, 2),
            "work_ms": round(self.work_ms, 2),
            "latency_ms": round(self.latency_ms, 2),
            "lock_wait_ms": round(self.lock_wait_ms, 2),
            "isolated": self.isolated,
            "long_hold": self.long_hold,
            "episode_id": self.episode_id,
        }


@dataclass(slots=True)
class RunnerOptions:
    detector_config: DetectorConfig | None = None
    isolation_config: IsolationConfig | None = None
    enable_isolation: bool = True
    evaluate_detector: bool = True
    priority_healthy: bool = True
    isolated_gate_interval_ms: float = 200.0
    use_isolated_gate: bool = True
    max_horizon_ms: float = 60_000.0


@dataclass(slots=True)
class ScenarioResult:
    plan: ScenarioPlan
    requests: list[RequestResult]
    observations: list[PathObservation]
    detections: list[Any]
    activation_events: list[dict[str, Any]]
    controller_snapshot: dict[str, Any]
    detector: ContentionDetector
    controller: IsolationController
    grid_steps: int
    finished_at_ms: float

    def path_results(self, path: str) -> list[RequestResult]:
        return [item for item in self.requests if item.path == path]

    def to_dict(self) -> dict[str, Any]:
        return {
            "uid": self.plan.uid,
            "seed": self.plan.seed,
            "fault_path": None if self.plan.fault is None else self.plan.fault.path,
            "fault_start_ms": None if self.plan.fault is None else self.plan.fault.start_ms,
            "duration_ms": self.plan.duration_ms,
            "grid_steps": self.grid_steps,
            "finished_at_ms": round(self.finished_at_ms, 2),
            "request_count": len(self.requests),
            "detections": [item.to_dict() for item in self.detections],
            "activation_events": self.activation_events,
            "controller": self.controller_snapshot,
            "requests": [item.to_dict() for item in self.requests],
        }


def _default_detector_config(plan: ScenarioPlan) -> DetectorConfig:
    baseline_ready = 2_500.0
    if plan.fault is not None:
        baseline_ready = min(2_500.0, max(1_500.0, plan.fault.start_ms - 700.0))
    return DetectorConfig(
        baseline_ready_ms=baseline_ready,
        window_ms=1_100.0,
        eval_interval_ms=plan.eval_interval_ms,
        min_window_samples=2,
        confirmations=2,
    )


def run_scenario(
    plan: ScenarioPlan, options: RunnerOptions | None = None
) -> ScenarioResult:
    options = options or RunnerOptions()
    specs = build_requests(plan)
    detector = ContentionDetector(
        options.detector_config or _default_detector_config(plan)
    )
    controller = IsolationController(
        options.isolation_config
        or IsolationConfig(max_delay_ms=200.0, target_interval_ms=180.0)
    )

    heap: list[tuple[float, float, int, RequestSpec, float, bool]] = []
    results: list[RequestResult] = []
    observations: list[PathObservation] = []
    pending_observations: list[tuple[float, PathObservation]] = []
    detections: list[Any] = []
    activation_events: list[dict[str, Any]] = []

    arrival_index = 0
    seq = 0
    lock_free_at = 0.0
    now = 0.0
    step = 0
    dt = plan.eval_interval_ms

    while now <= options.max_horizon_ms:
        now = step * dt
        step += 1

        while arrival_index < len(specs) and specs[arrival_index].arrival_ms <= now + 1e-9:
            spec = specs[arrival_index]
            arrival_index += 1
            admission = controller.admit(spec.path, spec.arrival_ms)
            heapq.heappush(
                heap,
                (
                    admission.scheduled_at_ms,
                    spec.arrival_ms,
                    seq,
                    spec,
                    admission.delay_ms,
                    admission.isolated,
                ),
            )
            seq += 1

        while heap:
            scheduled_at, arrival, _, spec, controller_delay, isolated = heapq.heappop(heap)
            acquired_at = max(lock_free_at, scheduled_at)
            release_at = acquired_at + spec.hold_ms
            completion_at = release_at + spec.work_ms
            lock_free_at = release_at
            result = RequestResult(
                request_id=spec.request_id,
                path=spec.path,
                arrival_ms=spec.arrival_ms,
                controller_delay_ms=controller_delay,
                scheduled_at_ms=scheduled_at,
                acquired_at_ms=acquired_at,
                release_at_ms=release_at,
                completion_ms=completion_at,
                hold_ms=spec.hold_ms,
                work_ms=spec.work_ms,
                latency_ms=completion_at - spec.arrival_ms,
                lock_wait_ms=max(0.0, acquired_at - spec.arrival_ms),
                isolated=isolated,
                long_hold=spec.long_hold,
                episode_id=spec.episode_id,
            )
            results.append(result)
            observation = PathObservation.create(
                path=spec.path,
                arrival_ms=spec.arrival_ms,
                completion_ms=completion_at,
                queue_ms=max(0.0, acquired_at - spec.arrival_ms),
                handler_ms=max(0.0, completion_at - acquired_at),
                trace_id=spec.request_id,
            )
            pending_observations.append((completion_at, observation))

        pending_observations.sort(key=lambda item: item[0])
        ready_observations: list[PathObservation] = []
        while pending_observations and pending_observations[0][0] <= now + 1e-9:
            _, observation = pending_observations.pop(0)
            ready_observations.append(observation)
            observations.append(observation)
            detector.observe(observation)

        if options.evaluate_detector and now >= detector.config.baseline_ready_ms:
            new_detections = detector.evaluate(now)
            for detection in new_detections:
                detections.append(detection)
                if options.enable_isolation:
                    controller.activate(
                        detection.path,
                        now,
                        score=detection.score,
                        reason=detection.reason,
                        ttl_ms=plan.duration_ms + plan.drain_ms - now + 5_000.0,
                    )
                    activation_events.append(
                        {
                            "path": detection.path,
                            "detected_at_ms": detection.detected_at_ms,
                            "activated_at_ms": now,
                            "score": detection.score,
                            "reason": detection.reason,
                        }
                    )

        if arrival_index >= len(specs) and not heap and not pending_observations:
            break

    results.sort(key=lambda item: item.completion_ms)
    return ScenarioResult(
        plan=plan,
        requests=results,
        observations=observations,
        detections=detections,
        activation_events=activation_events,
        controller_snapshot=controller.snapshot(min(now, plan.duration_ms)),
        detector=detector,
        controller=controller,
        grid_steps=step,
        finished_at_ms=max((item.completion_ms for item in results), default=now),
    )
