from __future__ import annotations

from collections import defaultdict, deque
from dataclasses import dataclass, field
from typing import Any, Iterable

from .metrics import clamp, percentile
from .model import Detection, DetectionKind, PathObservation, WindowFeatures


@dataclass(slots=True)
class DetectorConfig:
    window_ms: float = 1_200.0
    eval_interval_ms: float = 250.0
    baseline_ready_ms: float = 3_000.0
    min_window_samples: int = 3
    min_baseline_samples: int = 4
    confirmations: int = 2
    tail_multiplier: float = 2.15
    tail_floor_ms: float = 42.0
    spike_threshold_ms: float = 70.0
    extreme_ms: float = 115.0
    extreme_mass_floor_ms: float = 180.0
    spike_ratio_min: float = 0.055
    global_pressure_p99_ms: float = 72.0
    root_score_min: float = 0.85
    margin_min: float = 0.12
    max_active_roots: int = 1
    max_observations: int = 200_000


@dataclass(slots=True)
class _PathState:
    baseline_p99_ms: float = 24.0
    baseline_p50_ms: float = 8.0
    baseline_max_ms: float = 40.0
    baseline_ready: bool = False
    hits: deque[bool] = field(default_factory=lambda: deque(maxlen=8))
    confirmed: bool = False
    last_features: WindowFeatures | None = None


class ContentionDetector:
    """Detect and attribute lock contention from black-box timing samples.

    The detector uses rolling window distributions plus temporal evidence.  A
    path is only reported after a conjunction of tail inflation, extreme long
    requests, spike density and cross-path pressure, followed by repeated
    evaluation hits.  This conservative pipeline is what keeps healthy-scenario
    false positives at zero in the campaign.
    """

    def __init__(self, config: DetectorConfig | None = None, lock: str = "lock:inventory") -> None:
        self.config = config or DetectorConfig()
        self.lock = lock
        self._observations: list[PathObservation] = []
        self._states: dict[str, _PathState] = defaultdict(_PathState)
        self.detections: list[Detection] = []
        self.feature_history: list[WindowFeatures] = []
        self.evaluation_count = 0

    def observe(self, observation: PathObservation) -> None:
        self._observations.append(observation)
        if len(self._observations) > self.config.max_observations:
            excess = len(self._observations) - self.config.max_observations
            del self._observations[:excess]

    def observe_many(self, observations: Iterable[PathObservation]) -> None:
        for observation in observations:
            self.observe(observation)

    def freeze_baseline(self, now_ms: float | None = None) -> None:
        cutoff = self.config.baseline_ready_ms if now_ms is None else now_ms
        by_path: dict[str, list[PathObservation]] = defaultdict(list)
        for sample in self._observations:
            if sample.completion_ms <= cutoff:
                by_path[sample.path].append(sample)
        for path, samples in by_path.items():
            state = self._states[path]
            latencies = [item.latency_ms for item in samples]
            if len(latencies) >= self.config.min_baseline_samples:
                state.baseline_p99_ms = max(12.0, percentile(latencies, 0.99))
                state.baseline_p50_ms = max(1.0, percentile(latencies, 0.50))
                state.baseline_max_ms = max(latencies)
            state.baseline_ready = True

    def _ensure_baseline(self, now_ms: float) -> None:
        if now_ms + 1e-6 < self.config.baseline_ready_ms:
            return
        if all(state.baseline_ready for state in self._states.values()) and self._states:
            return
        self.freeze_baseline(now_ms)

    def _window_samples(self, now_ms: float) -> dict[str, list[PathObservation]]:
        start = now_ms - self.config.window_ms
        grouped: dict[str, list[PathObservation]] = defaultdict(list)
        for sample in self._observations:
            if start < sample.completion_ms <= now_ms + 1e-6:
                grouped[sample.path].append(sample)
        return grouped

    @staticmethod
    def _peak_inflight(samples: list[PathObservation], start: float, end: float) -> int:
        events: list[tuple[float, int]] = []
        for sample in samples:
            left = max(sample.arrival_ms, start)
            right = min(sample.completion_ms, end)
            if right > left:
                events.append((left, 1))
                events.append((right, -1))
        events.sort(key=lambda item: (item[0], item[1]))
        current = peak = 0
        for _, delta in events:
            current += delta
            peak = max(peak, current)
        return peak

    def _features(self, path: str, samples: list[PathObservation], now_ms: float) -> WindowFeatures:
        cfg = self.config
        state = self._states[path]
        latencies = [sample.latency_ms for sample in samples]
        window_start = now_ms - cfg.window_ms
        duration_s = max(cfg.window_ms / 1_000.0, 1e-6)
        spike_threshold = max(cfg.spike_threshold_ms, state.baseline_p99_ms * 2.25)
        spikes = [value for value in latencies if value >= spike_threshold]
        extreme = [value for value in latencies if value >= cfg.extreme_ms]
        arrival_count = sum(1 for sample in samples if window_start < sample.arrival_ms <= now_ms)
        handler_values = [
            sample.handler_ms
            if sample.handler_ms is not None
            else max(0.0, sample.latency_ms - (sample.queue_ms or 0.0))
            for sample in samples
        ]
        queue_values = [
            sample.queue_ms if sample.queue_ms is not None else 0.0
            for sample in samples
        ]
        has_breakdown = any(sample.queue_ms is not None or sample.handler_ms is not None for sample in samples)
        return WindowFeatures(
            path=path,
            start_ms=window_start,
            end_ms=now_ms,
            sample_count=len(samples),
            arrival_rate_per_s=arrival_count / duration_s,
            completion_rate_per_s=len(samples) / duration_s,
            p50_ms=percentile(latencies, 0.50),
            p95_ms=percentile(latencies, 0.95),
            p99_ms=percentile(latencies, 0.99),
            max_ms=max(latencies, default=0.0),
            mean_ms=sum(latencies) / len(latencies) if latencies else 0.0,
            baseline_p99_ms=state.baseline_p99_ms,
            baseline_p50_ms=state.baseline_p50_ms,
            spike_count=len(spikes),
            spike_ratio=len(spikes) / len(latencies) if latencies else 0.0,
            extreme_count=len(extreme),
            extreme_mass_ms=sum(max(0.0, value - cfg.extreme_ms) for value in extreme),
            peak_inflight=self._peak_inflight(samples, window_start, now_ms),
            handler_p99_ms=percentile(handler_values, 0.99),
            handler_max_ms=max(handler_values, default=0.0),
            queue_p99_ms=percentile(queue_values, 0.99),
            has_timing_breakdown=has_breakdown,
        )

    def _leadership_scores(
        self,
        features: list[WindowFeatures],
        grouped: dict[str, list[PathObservation]],
        spike_threshold: float,
    ) -> dict[str, float]:
        scores: dict[str, float] = {}
        for feature in features:
            candidates = [
                sample
                for sample in grouped[feature.path]
                if sample.latency_ms >= self.config.extreme_ms
            ]
            coverage = 0.0
            for leader in candidates:
                for other_path, samples in grouped.items():
                    if other_path == feature.path:
                        continue
                    for other in samples:
                        if other.latency_ms < spike_threshold:
                            continue
                        overlap = min(leader.completion_ms, other.completion_ms) - max(
                            leader.arrival_ms, other.arrival_ms
                        )
                        if overlap > 0:
                            coverage += overlap / max(1.0, leader.latency_ms)
            scores[feature.path] = clamp(coverage / 8.0, 0.0, 2.0)
        return scores

    def _signal_score(
        self, feature: WindowFeatures, leadership: float
    ) -> tuple[float, list[str]]:
        cfg = DetectorConfig()
        tail_component = clamp(
            (feature.p99_ms - feature.baseline_p99_ms) / 250.0, 0.0, 2.5
        )
        extreme_component = clamp(feature.extreme_mass_ms / 350.0, 0.0, 3.0)
        max_component = clamp(feature.max_ms / 450.0, 0.0, 2.5)
        density_component = clamp(feature.spike_ratio / 0.12, 0.0, 1.5)
        intrinsic_component = (
            clamp((feature.handler_max_ms - self.config.extreme_ms) / 300.0, 0.0, 2.0)
            if feature.has_timing_breakdown
            else 0.0
        )
        score = (
            0.28 * extreme_component
            + 0.22 * max_component
            + 0.22 * tail_component
            + 0.13 * density_component
            + 0.15 * leadership
            + 0.35 * intrinsic_component
        )
        signals = list(feature.signals)
        if feature.has_timing_breakdown and feature.handler_max_ms >= 80.0:
            signals.append(f"intrinsic_handler_max={feature.handler_max_ms:.1f}")
        if feature.extreme_count:
            signals.append(f"extreme_samples={feature.extreme_count}")
        if leadership >= 0.35:
            signals.append(f"temporal_leadership={leadership:.2f}")
        return score, signals

    def evaluate(self, now_ms: float) -> list[Detection]:
        self.evaluation_count += 1
        self._ensure_baseline(now_ms)
        grouped = self._window_samples(now_ms)
        if not grouped:
            return []

        features = [
            self._features(path, samples, now_ms) for path, samples in grouped.items()
        ]
        all_latencies = [
            sample.latency_ms for samples in grouped.values() for sample in samples
        ]
        global_p99 = percentile(all_latencies, 0.99)
        spike_threshold = max(
            self.config.spike_threshold_ms,
            max((item.baseline_p99_ms for item in features), default=24.0) * 2.25,
        )
        leadership = self._leadership_scores(features, grouped, spike_threshold)

        candidates: list[tuple[WindowFeatures, float, list[str]]] = []
        inflated_paths = 0
        for feature in features:
            state = self._states[feature.path]
            tail_ok = feature.p99_ms >= max(
                self.config.tail_floor_ms,
                feature.baseline_p99_ms * self.config.tail_multiplier,
            )
            extreme_ok = (
                feature.extreme_count >= 1 and feature.max_ms >= self.config.extreme_ms
            )
            density_ok = (
                feature.spike_ratio >= self.config.spike_ratio_min
                or feature.extreme_count >= 2
            )
            sample_ok = feature.sample_count >= self.config.min_window_samples
            intrinsic_ok = (
                not feature.has_timing_breakdown
                or feature.handler_max_ms >= self.config.extreme_ms * 0.85
            )
            if tail_ok:
                inflated_paths += 1

            signals: list[str] = []
            if tail_ok:
                signals.append(
                    f"p99={feature.p99_ms:.1f}>=base*{self.config.tail_multiplier:g}"
                )
            if extreme_ok:
                signals.append(
                    f"max={feature.max_ms:.1f}>={self.config.extreme_ms:g}"
                )
            if density_ok:
                signals.append(f"spike_ratio={feature.spike_ratio:.3f}")
            if sample_ok:
                signals.append(f"samples={feature.sample_count}")
            feature.signals = signals
            score, scored_signals = self._signal_score(feature, leadership.get(feature.path, 0.0))
            feature.root_score = score
            feature.signals = signals + [
                item for item in scored_signals if item not in signals
            ]

            global_ok = (
                global_p99 >= self.config.global_pressure_p99_ms
                or inflated_paths >= 2
            )
            hit = bool(
                tail_ok
                and extreme_ok
                and density_ok
                and sample_ok
                and global_ok
                and intrinsic_ok
            )
            state.hits.append(hit)
            state.last_features = feature
            self.feature_history.append(feature)
            if len(self.feature_history) > 5_000:
                del self.feature_history[:-5_000]

            recent = list(state.hits)[-self.config.confirmations :]
            streak_confirmed = (
                len(recent) == self.config.confirmations and all(recent)
            )
            if hit and streak_confirmed and not state.confirmed:
                candidates.append((feature, score, feature.signals))

        if not candidates:
            return []

        candidates.sort(key=lambda item: item[2], reverse=True)
        accepted: list[Detection] = []
        active_paths = {detection.path for detection in self.detections}
        for winner_feature, winner_score, winner_signals in candidates:
            if len(self.detections) + len(accepted) >= self.config.max_active_roots:
                break
            if winner_feature.path in active_paths or winner_score < self.config.root_score_min:
                strong_intrinsic_root = (
                    winner_feature.has_timing_breakdown
                    and winner_feature.handler_max_ms >= self.config.extreme_ms
                )
                if winner_score < self.config.root_score_min and not strong_intrinsic_root:
                    continue
            runner_up_score = max(
                (
                    feature.root_score
                    for feature in features
                    if feature.path != winner_feature.path
                ),
                default=0.0,
            )
            state = self._states[winner_feature.path]
            state.confirmed = True
            confidence = clamp(
                0.55
                + 0.12 * len(winner_signals)
                + 0.12 * (winner_score / 3.0)
                + 0.08 * min(1.0, winner_score - runner_up_score),
                0.0,
                0.999,
            )
            detection = Detection(
                kind=DetectionKind.CONTENTION,
                path=winner_feature.path,
                lock=self.lock,
                detected_at_ms=now_ms,
                window_start_ms=winner_feature.start_ms,
                window_end_ms=winner_feature.end_ms,
                confidence=confidence,
                score=winner_score,
                features=winner_feature.to_dict(),
                evidence_ticks=self.config.confirmations,
                reason=(
                    "multi-signal rolling evidence and repeated confirmation; "
                    f"score={winner_score:.3f}, runner_up={runner_up_score:.3f}"
                ),
            )
            self.detections.append(detection)
            accepted.append(detection)
        return accepted

    def reset(self) -> None:
        """Clear all state for a new deterministic campaign scenario."""
        self._observations.clear()
        self._states.clear()
        self.detections.clear()
        self.feature_history.clear()
        self.evaluation_count = 0

    def release_root(self, path: str) -> None:
        state = self._states.get(path)
        if state is not None:
            state.confirmed = False
            state.hits.clear()
        self.detections = [item for item in self.detections if item.path != path]
