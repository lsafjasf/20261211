from __future__ import annotations

import hashlib
import random
from collections import deque
from dataclasses import dataclass, field
from statistics import mean

from .controller import (
    BudgetConfig,
    BudgetDecision,
    LatencyMode,
    PrefetchBudgetController,
)
from .ledger import IdempotencyLedger, MessageIdentity
from .metrics import MetricsCollector, read_rss_bytes


PhaseRange = tuple[str, int, int, tuple[float, float]]
DEFAULT_PHASES: tuple[PhaseRange, ...] = (
    ("normal", 0, 6_000, (6.0, 20.0)),
    ("high", 6_000, 22_000, (45.0, 88.0)),
    ("recovery", 22_000, 30_000, (6.0, 20.0)),
)


@dataclass(frozen=True)
class SimConfig:
    duration_ms: int = 30_000
    tick_ms: int = 1
    seed: int = 20261211
    policy: str = "adaptive"
    initial_backlog: int = 120_000
    input_rate_per_s: float = 0.0
    base_budget: int = 1_000
    min_budget: int = 96
    worker_count: int = 32
    service_min_ms: float = 0.8
    service_max_ms: float = 4.2
    control_interval_ms: int = 20
    sample_interval_ms: int = 50
    rss_sample_interval_ms: int = 500
    redelivery_delay_ms: int = 35
    ack_loss_probability: float = 0.00006
    handler_failure_probability: float = 0.0
    average_message_bytes: int = 2_048
    phases: tuple[PhaseRange, ...] = DEFAULT_PHASES

    def __post_init__(self) -> None:
        if self.policy not in {"adaptive", "static"}:
            raise ValueError("policy must be adaptive or static")
        if self.duration_ms <= 0 or self.tick_ms <= 0:
            raise ValueError("duration and tick must be positive")
        if self.worker_count <= 0 or self.base_budget <= 0:
            raise ValueError("worker count and budget must be positive")
        if self.input_rate_per_s < 0:
            raise ValueError("input_rate_per_s must be non-negative")
        if not 0.0 <= self.ack_loss_probability <= 1.0:
            raise ValueError("ack_loss_probability must be in [0, 1]")


@dataclass
class Message:
    id: int
    payload_bytes: int
    attempt: int = 1

    def identity(self) -> MessageIdentity:
        digest = hashlib.sha256(f"message-{self.id}".encode("ascii")).hexdigest()
        return MessageIdentity(message_id=f"msg-{self.id:08d}", content_hash=digest)


@dataclass
class InTransit:
    message: Message
    arrive_at_ms: int
    upstream_latency_ms: float
    dispatched_at_ms: int


@dataclass
class ActiveProcessing:
    message: Message
    start_ms: int
    finish_ms: float
    worker_id: int
    identity: MessageIdentity
    dispatched_at_ms: int
    duplicate_suppressed: bool = False


@dataclass
class DecisionPoint:
    at_ms: int
    target_budget: int
    ewma_ms: float
    ratio: float
    mode: str
    unacked: int


class MessageConsumptionSimulation:
    """Virtual-time simulation of the dynamic prefetch runtime."""

    def __init__(self, config: SimConfig | None = None) -> None:
        self.config = config or SimConfig()
        seed_offset = 0 if self.config.policy == "adaptive" else 7919
        self.rng = random.Random(self.config.seed + seed_offset)
        self.metrics = MetricsCollector()
        self.controller = PrefetchBudgetController(BudgetConfig(
            base_budget=self.config.base_budget,
            min_budget=self.config.min_budget,
            latency_low_ms=18.0,
            latency_high_ms=50.0,
            high_reduction_ratio=0.70,
            ewma_alpha=0.35,
            enter_samples=2,
            exit_samples=3,
            memory_budget_bytes=320 * 1024 * 1024,
        ))
        self.ledger = IdempotencyLedger(ttl_seconds=3_600, max_entries=200_000)
        self.broker_queue: deque[Message] = deque(
            Message(identifier, self.rng.randint(256, 4_096))
            for identifier in range(1, self.config.initial_backlog + 1)
        )
        self.next_message_id = self.config.initial_backlog + 1
        self.arrival_accumulator = 0.0
        self.redeliveries: list[tuple[int, Message]] = []
        self.in_transit: list[InTransit] = []
        self.ready_queue: deque[InTransit] = deque()
        self.active: list[ActiveProcessing] = []
        self.recent_upstream: deque[float] = deque(maxlen=512)
        self.decisions: list[DecisionPoint] = []
        self.ack_losses = 0
        self.handler_failures = 0
        self.duplicate_deliveries = 0
        self.acked = 0
        self.worker_seq = 0
        self.latest_decision: BudgetDecision = self._static_decision(12.0)
        self._initialize_controller()

    def _static_decision(self, latency_ms: float) -> BudgetDecision:
        return BudgetDecision(
            target_budget=self.config.base_budget,
            latency_ewma_ms=latency_ms,
            ratio=1.0,
            mode=LatencyMode.NORMAL,
            high_latency=False,
            memory_limited=False,
        )

    def _initialize_controller(self) -> None:
        if self.config.policy == "adaptive":
            sample = self.rng.uniform(*DEFAULT_PHASES[0][3])
            self.latest_decision = self.controller.update(
                sample, self.config.average_message_bytes
            )
            self.recent_upstream.append(sample)

    def phase_at(self, now_ms: int) -> PhaseRange:
        for phase in self.config.phases:
            if phase[1] <= now_ms < phase[2]:
                return phase
        last = self.config.phases[-1]
        return ("drain", last[2], last[2] + 5_000, DEFAULT_PHASES[0][3])

    def outstanding(self) -> int:
        return len(self.in_transit) + len(self.ready_queue) + len(self.active)

    def has_work(self) -> bool:
        return bool(
            self.broker_queue or self.redeliveries or self.in_transit
            or self.ready_queue or self.active
        )

    def run(self) -> "MessageConsumptionSimulation":
        for now_ms in range(0, self.config.duration_ms, self.config.tick_ms):
            self._tick(now_ms)
        drain_deadline = self.config.duration_ms + 5_000
        now_ms = self.config.duration_ms
        while now_ms < drain_deadline and self.has_work():
            self._tick(now_ms, generate_arrivals=False)
            now_ms += self.config.tick_ms
        return self

    def _tick(self, now_ms: int, generate_arrivals: bool = True) -> None:
        phase_name, phase_start, phase_end, latency_range = self.phase_at(now_ms)
        phase_window = self.metrics.window(phase_name, phase_start)
        overall = self.metrics.window("overall", 0)

        if generate_arrivals:
            self._generate_arrivals()
        self._move_due_redeliveries(now_ms)
        self._complete_active(now_ms, phase_name, phase_window, overall)
        self._move_arrived(now_ms)
        self._assign_ready_work(now_ms, phase_window, overall)
        self._update_control(now_ms, latency_range)
        self._sample_metrics(now_ms, phase_window, overall)
        self._pull_from_broker(now_ms, latency_range, phase_window, overall)

    def _generate_arrivals(self) -> None:
        rate = self.config.input_rate_per_s
        if rate <= 0:
            return
        self.arrival_accumulator += rate * self.config.tick_ms / 1_000.0
        while self.arrival_accumulator >= 1.0:
            self.broker_queue.append(Message(
                self.next_message_id,
                self.rng.randint(256, 4_096),
            ))
            self.next_message_id += 1
            self.arrival_accumulator -= 1.0

    def _move_due_redeliveries(self, now_ms: int) -> None:
        pending: list[tuple[int, Message]] = []
        for due_at, message in self.redeliveries:
            if due_at <= now_ms:
                self.broker_queue.append(message)
            else:
                pending.append((due_at, message))
        self.redeliveries = pending

    def _complete_active(
        self,
        now_ms: int,
        phase_name: str,
        phase_window,
        overall,
    ) -> None:
        remaining: list[ActiveProcessing] = []
        for active in self.active:
            if active.finish_ms > now_ms:
                remaining.append(active)
                continue
            phase_window.completed += 1
            overall.completed += 1
            self.ledger.complete(
                active.identity,
                outcome="duplicate_suppressed" if active.duplicate_suppressed else "success",
                now=now_ms / 1000.0,
            )
            if self.rng.random() < self.config.ack_loss_probability:
                self.ack_losses += 1
                active.message.attempt += 1
                self.redeliveries.append((
                    now_ms + self.config.redelivery_delay_ms,
                    active.message,
                ))
            else:
                self.acked += 1
        self.active = remaining

    def _move_arrived(self, now_ms: int) -> None:
        remaining: list[InTransit] = []
        for envelope in self.in_transit:
            if envelope.arrive_at_ms <= now_ms:
                self.ready_queue.append(envelope)
            else:
                remaining.append(envelope)
        self.in_transit = remaining

    def _assign_ready_work(self, now_ms: int, phase_window, overall) -> None:
        while self.ready_queue and len(self.active) < self.config.worker_count:
            envelope = self.ready_queue.popleft()
            message = envelope.message
            identity = message.identity()
            is_duplicate_ledger, entry = self.ledger.begin_delivery(
                identity, now=now_ms / 1000.0
            )
            suppressed = bool(
                is_duplicate_ledger and entry.completed_at is not None
            )
            if suppressed:
                service_ms = 0.2
            elif self.rng.random() < self.config.handler_failure_probability:
                service_ms = self.rng.uniform(
                    self.config.service_min_ms, self.config.service_max_ms
                )
                self.handler_failures += 1
            else:
                service_ms = self.rng.uniform(
                    self.config.service_min_ms, self.config.service_max_ms
                )
            latency_ms = now_ms - envelope.dispatched_at_ms
            phase_window.record_latency(latency_ms)
            overall.record_latency(latency_ms)
            self.worker_seq += 1
            self.active.append(ActiveProcessing(
                message=message,
                start_ms=now_ms,
                finish_ms=now_ms + service_ms,
                worker_id=self.worker_seq,
                identity=identity,
                dispatched_at_ms=envelope.dispatched_at_ms,
                duplicate_suppressed=suppressed,
            ))

    def _update_control(self, now_ms: int, latency_range: tuple[float, float]) -> None:
        if now_ms % self.config.control_interval_ms != 0:
            return
        if self.recent_upstream:
            observed = mean(self.recent_upstream)
        else:
            observed = self.rng.uniform(*latency_range)
        if self.config.policy == "adaptive":
            decision = self.controller.update(
                observed, self.config.average_message_bytes
            )
        else:
            decision = self._static_decision(observed)
        self.latest_decision = decision
        self.decisions.append(DecisionPoint(
            at_ms=now_ms,
            target_budget=decision.target_budget,
            ewma_ms=decision.latency_ewma_ms,
            ratio=decision.ratio,
            mode=decision.mode.value,
            unacked=self.outstanding(),
        ))

    def _sample_metrics(self, now_ms: int, phase_window, overall) -> None:
        unacked = self.outstanding()
        target = self.latest_decision.target_budget
        if now_ms % self.config.sample_interval_ms == 0:
            phase_window.record_unacked(now_ms, unacked, target)
            overall.record_unacked(now_ms, unacked, target)
        if now_ms % self.config.rss_sample_interval_ms == 0:
            rss = read_rss_bytes()
            phase_window.record_rss(rss)
            overall.record_rss(rss)

    def _pull_from_broker(
        self,
        now_ms: int,
        latency_range: tuple[float, float],
        phase_window,
        overall,
    ) -> None:
        used = self.outstanding()
        target = self.latest_decision.target_budget
        while used < target and self.broker_queue:
            message = self.broker_queue.popleft()
            phase_window.delivery_attempts += 1
            overall.delivery_attempts += 1
            if message.attempt > 1:
                self.duplicate_deliveries += 1
                phase_window.duplicate_deliveries += 1
                overall.duplicate_deliveries += 1
            upstream_latency = self.rng.uniform(*latency_range)
            phase_window.record_upstream(upstream_latency)
            overall.record_upstream(upstream_latency)
            self.recent_upstream.append(upstream_latency)
            self.in_transit.append(InTransit(
                message=message,
                arrive_at_ms=now_ms + int(round(upstream_latency)),
                upstream_latency_ms=upstream_latency,
                dispatched_at_ms=now_ms,
            ))
            used += 1

    def report(self) -> dict:
        windows = self.metrics.report()
        high = windows.get("high", {})
        overall = windows.get("overall", {})
        decision_targets = [item.target_budget for item in self.decisions]
        high_phase = next((phase for phase in self.config.phases if phase[0] == "high"), None)
        high_start = high_phase[1] if high_phase else 0
        high_end = high_phase[2] if high_phase else self.config.duration_ms
        high_decisions = [item for item in self.decisions if high_start <= item.at_ms < high_end]
        settled_decisions = [
            item for item in high_decisions if item.at_ms >= high_start + 500
        ]
        high_targets = [item.target_budget for item in high_decisions]
        high_unacked = [item.unacked for item in high_decisions]
        settled_unacked = [item.unacked for item in settled_decisions]
        normal_phase = next((phase for phase in self.config.phases if phase[0] == "normal"), None)
        normal_end = normal_phase[2] if normal_phase else high_start
        normal_decisions = [item for item in self.decisions if item.at_ms < normal_end]
        normal_unacked = [item.unacked for item in normal_decisions]
        normal_settled = [
            item.unacked for item in normal_decisions
            if item.at_ms >= (normal_phase[1] if normal_phase else 0) + 200
        ]
        return {
            "policy": self.config.policy,
            "seed": self.config.seed,
            "counters": {
                "initial_backlog": self.config.initial_backlog,
                "acked": self.acked,
                "ack_losses": self.ack_losses,
                "handler_failures": self.handler_failures,
                "duplicate_deliveries": self.duplicate_deliveries,
                "ledger_duplicate_suppressed": self.ledger.duplicate_seen,
                "ledger_size": self.ledger.size(),
                "broker_remaining": len(self.broker_queue),
            },
            "overall": overall,
            "normal": windows.get("normal", {}),
            "high": high,
            "recovery": windows.get("recovery", {}),
            "control": {
                "base_budget": self.config.base_budget,
                "normal_unacked_avg": mean(normal_unacked) if normal_unacked else 0.0,
                "high_target_min": min(high_targets, default=0),
                "high_target_final": high_targets[-1] if high_targets else 0,
                "high_target_avg": mean(high_targets) if high_targets else 0.0,
                "high_unacked_avg": mean(high_unacked) if high_unacked else 0.0,
                "high_unacked_max": max(high_unacked, default=0),
                "high_settled_unacked_avg": mean(settled_unacked) if settled_unacked else 0.0,
                "high_settled_unacked_max": max(settled_unacked, default=0),
                "normal_settled_unacked_avg": mean(normal_settled) if normal_settled else 0.0,
                "high_settled_reduction_vs_normal": (
                    1.0 - (mean(settled_unacked) / mean(normal_settled))
                    if settled_unacked and normal_settled and mean(normal_settled) > 0
                    else 0.0
                ),
                "target_reduction_vs_base": (
                    1.0 - (min(high_targets) / self.config.base_budget)
                    if high_targets else 0.0
                ),
            },
        }
