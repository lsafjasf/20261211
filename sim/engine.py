from __future__ import annotations

from dataclasses import dataclass, field
from typing import Any

from lockguard import ContentionDetector, DetectorConfig, IsolationConfig, IsolationController
from lockguard.model import PathObservation

from .runner import RequestResult, RunnerOptions, ScenarioResult, _default_detector_config
from .traffic import RequestSpec, ScenarioPlan, build_requests


@dataclass(slots=True)
class LiveRequest:
    spec: RequestSpec
    arrival_ms: float
    controller_delay_ms: float
    ready_at_ms: float
    isolated_at_arrival: bool
    acquired_at_ms: float | None = None
    release_at_ms: float | None = None
    completion_ms: float | None = None
    hold_remaining_ms: float = 0.0
    work_remaining_ms: float = 0.0


def _select_next(waiting: list[LiveRequest], now: float, isolated_paths: set[str],
                 priority_healthy: bool) -> LiveRequest | None:
    ready = [item for item in waiting if item.ready_at_ms <= now + 1e-9]
    if not ready:
        return None
    if priority_healthy and isolated_paths:
        healthy = [item for item in ready if item.spec.path not in isolated_paths]
        if healthy:
            return min(healthy, key=lambda item: (item.arrival_ms, item.spec.request_id))
    return min(ready, key=lambda item: (item.arrival_ms, item.spec.request_id))


def run_tick_scenario(plan: ScenarioPlan, options: RunnerOptions | None = None,
                     tick_ms: float = 5.0) -> ScenarioResult:
    options = options or RunnerOptions()
    specs = build_requests(plan)
    detector = ContentionDetector(
        options.detector_config or _default_detector_config(plan)
    )
    controller = IsolationController(
        options.isolation_config
        or IsolationConfig(max_delay_ms=200.0, target_interval_ms=200.0)
    )

    waiting: list[LiveRequest] = []
    workers: list[LiveRequest] = []
    lock_holder: LiveRequest | None = None
    completed: list[LiveRequest] = []
    gate_queues: dict[str, list[LiveRequest]] = {}
    gate_next_release: dict[str, float] = {}
    results: list[RequestResult] = []
    observations: list[PathObservation] = []
    fed_observation_ids: set[str] = set()
    detections: list[Any] = []
    activation_events: list[dict[str, Any]] = []
    arrival_index = 0
    now = 0.0
    step = 0
    dt = plan.eval_interval_ms
    max_steps = int(options.max_horizon_ms / tick_ms)
    eval_ticks = max(1, int(round(dt / tick_ms)))

    while step <= max_steps:
        now = step * tick_ms
        step += 1

        while arrival_index < len(specs) and specs[arrival_index].arrival_ms <= now + 1e-9:
            spec = specs[arrival_index]
            arrival_index += 1
            admission = controller.admit(spec.path, spec.arrival_ms)
            live = LiveRequest(
                    spec=spec,
                    arrival_ms=spec.arrival_ms,
                    controller_delay_ms=admission.delay_ms,
                    ready_at_ms=admission.scheduled_at_ms,
                    isolated_at_arrival=admission.isolated,
                )
            if (
                options.use_isolated_gate
                and options.enable_isolation
                and admission.isolated
            ):
                gate_queues.setdefault(spec.path, []).append(live)
                gate_next_release.setdefault(spec.path, spec.arrival_ms)
            else:
                waiting.append(live)

        if options.use_isolated_gate and options.enable_isolation:
            active_paths_now = set(controller.active_paths(now))
            for path, queue in list(gate_queues.items()):
                if path not in active_paths_now:
                    waiting.extend(queue)
                    queue.clear()
                    gate_next_release.pop(path, None)
                    continue
                while queue and now + 1e-9 >= gate_next_release.get(path, 0.0):
                    item = queue.pop(0)
                    item.controller_delay_ms = max(0.0, now - item.arrival_ms)
                    item.ready_at_ms = now
                    waiting.append(item)
                    gate_next_release[path] = now + options.isolated_gate_interval_ms
            gate_queues = {path: queue for path, queue in gate_queues.items() if queue}

        if lock_holder is not None:
            lock_holder.hold_remaining_ms -= tick_ms
            if lock_holder.hold_remaining_ms <= 0:
                lock_holder.release_at_ms = now
                lock_holder.work_remaining_ms = max(0.0, lock_holder.spec.work_ms)
                workers.append(lock_holder)
                lock_holder = None

        if lock_holder is None:
            isolated_paths = set(controller.active_paths(now)) if options.enable_isolation else set()
            next_request = _select_next(
                waiting, now, isolated_paths, getattr(options, "priority_healthy", True)
            )
            if next_request is not None:
                waiting.remove(next_request)
                lock_holder = next_request
                lock_holder.acquired_at_ms = now
                lock_holder.hold_remaining_ms = next_request.spec.hold_ms

        still_working: list[LiveRequest] = []
        for worker in workers:
            worker.work_remaining_ms -= tick_ms
            if worker.work_remaining_ms <= 0:
                worker.completion_ms = now
                completed.append(worker)
            else:
                still_working.append(worker)
        workers = still_working

        eval_due = step % eval_ticks == 0
        if eval_due and options.evaluate_detector and now >= detector.config.baseline_ready_ms:
            new_observations: list[PathObservation] = []
            for item in completed:
                if item.spec.request_id in fed_observation_ids:
                    continue
                fed_observation_ids.add(item.spec.request_id)
                observation = PathObservation.create(
                    path=item.spec.path,
                    arrival_ms=item.arrival_ms,
                    completion_ms=item.completion_ms or now,
                    queue_ms=max(0.0, (item.acquired_at_ms or now) - item.arrival_ms),
                    handler_ms=max(0.0, (item.completion_ms or now) - (item.acquired_at_ms or now)),
                    trace_id=item.spec.request_id,
                )
                observations.append(observation)
                new_observations.append(observation)
            detector.observe_many(new_observations)
            for detection in detector.evaluate(now):
                detections.append(detection)
                if options.enable_isolation:
                    controller.activate(
                        detection.path,
                        now,
                        score=detection.score,
                        reason=detection.reason,
                        ttl_ms=plan.duration_ms + plan.drain_ms - now + 5_000.0,
                    )
                    activation_events.append({
                        "path": detection.path,
                        "detected_at_ms": detection.detected_at_ms,
                        "activated_at_ms": now,
                        "score": detection.score,
                        "reason": detection.reason,
                    })

        if (
            arrival_index >= len(specs)
            and not waiting
            and lock_holder is None
            and not workers
            and len(completed) == len(specs)
        ):
            break

    for item in sorted(completed, key=lambda value: value.completion_ms or 0.0):
        completion = item.completion_ms or now
        acquired = item.acquired_at_ms or item.arrival_ms
        release = item.release_at_ms or acquired + item.spec.hold_ms
        results.append(
            RequestResult(
                request_id=item.spec.request_id,
                path=item.spec.path,
                arrival_ms=item.arrival_ms,
                controller_delay_ms=item.controller_delay_ms,
                scheduled_at_ms=item.ready_at_ms,
                acquired_at_ms=acquired,
                release_at_ms=release,
                completion_ms=completion,
                hold_ms=item.spec.hold_ms,
                work_ms=item.spec.work_ms,
                latency_ms=completion - item.arrival_ms,
                lock_wait_ms=max(0.0, acquired - item.arrival_ms),
                isolated=item.isolated_at_arrival
                or item.spec.path in controller.active_paths(completion),
                long_hold=item.spec.long_hold,
                episode_id=item.spec.episode_id,
            )
        )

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
        finished_at_ms=max((item.completion_ms or now) for item in completed),
    )
