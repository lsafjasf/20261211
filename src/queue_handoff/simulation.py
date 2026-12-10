from __future__ import annotations

import heapq
from collections import Counter

from .ledger import IdempotencyLedger
from .models import BatchReport, SimulationConfig, SimulationReport
from .planner import DRAIN_DEADLINE_SECONDS, evaluate_report, plan_batches
from .protocol import HandoffCoordinator, ShardState


def run_backlog_migration(
    config: SimulationConfig | None = None,
) -> SimulationReport:
    cfg = config or SimulationConfig()
    cfg.validate()

    ticks_per_second = cfg.ticks_per_second
    dt = cfg.dt_seconds
    service_ticks = cfg.ticks(cfg.service_delay_seconds)
    lease_ttl_ticks = cfg.ticks(cfg.lease_ttl_seconds)
    seal_ticks = cfg.ticks(cfg.seal_to_activate_seconds)
    route_ticks = cfg.ticks(cfg.route_convergence_seconds)
    first_batch_start = cfg.ticks(cfg.first_batch_at_seconds)
    batch_interval_ticks = cfg.ticks(cfg.batch_interval_seconds)

    batch_shards = plan_batches(cfg.shard_count, cfg.batch_size)
    coordinator = HandoffCoordinator()
    ledger = IdempotencyLedger()

    old_states: list[ShardState] = []
    new_states: list[ShardState] = []
    active_states: list[ShardState] = []
    shard_backlog, remainder = divmod(cfg.total_records, cfg.shard_count)

    for shard_id in range(cfg.shard_count):
        shard_size = shard_backlog + (1 if shard_id < remainder else 0)
        old_state = ShardState(
            queue_name="user-feedback-queue",
            shard=shard_id,
            log_start=0,
            log_end=shard_size,
            epoch=1,
        )
        new_state = ShardState(
            queue_name="user-feedback-queue",
            shard=shard_id,
            log_start=0,
            log_end=shard_size,
            epoch=0,
        )
        old_states.append(old_state)
        new_states.append(new_state)
        active_states.append(old_state)

    handoffs: list[dict] = []
    for batch_id, shard_ids in enumerate(batch_shards):
        handoffs.append(
            {
                "batch_id": batch_id,
                "shard_ids": shard_ids,
                "start_tick": first_batch_start + batch_id * batch_interval_ticks,
                "seal_tick": None,
                "activate_tick": None,
                "route_ready_tick": None,
                "phase": "SCHEDULED",
                "leases_migrated": 0,
                "checksums_ok": True,
            }
        )

    completion_heap: list[tuple[int, int, int, str, int]] = []
    dispatch_credits = [0.0] * cfg.shard_count
    ack_buckets: Counter[int] = Counter()
    lease_expirations = 0
    redeliveries = 0
    leases_migrated = 0
    checksums_ok = True
    finish_tick: int | None = None
    max_ticks = cfg.ticks(DRAIN_DEADLINE_SECONDS + 120)
    tick = 0

    while tick < max_ticks:
        while completion_heap and completion_heap[0][0] <= tick:
            _, shard_id, seq, token, _attempt = heapq.heappop(completion_heap)
            state = active_states[shard_id]
            lease = state.leases.get(seq)
            if lease is None or lease.token != token:
                continue

            outcome = ledger.process(f"{shard_id}:{seq}")
            if not outcome.first_processing:
                redeliveries += 1
            ack = state.acknowledge(seq, token, state.epoch)
            if ack.status == "ACKED":
                ack_buckets[tick // ticks_per_second] += 1

        for shard_id, state in enumerate(active_states):
            expired = state.expire_due_leases(tick)
            if expired:
                lease_expirations += len(expired)

        for handoff in handoffs:
            phase = handoff["phase"]
            if phase == "SCHEDULED" and tick >= handoff["start_tick"]:
                handoff["seal_tick"] = tick
                handoff["phase"] = "SEALING"
                coordinator.seal_batch(
                    [old_states[shard_id] for shard_id in handoff["shard_ids"]]
                )
            elif phase == "SEALING" and tick >= handoff["seal_tick"] + seal_ticks:
                migrated_in_batch = 0
                batch_checksum_ok = True
                for shard_id in handoff["shard_ids"]:
                    manifest, migrated = coordinator.transfer_one(
                        old_states[shard_id],
                        new_states[shard_id],
                        tick,
                    )
                    batch_checksum_ok = (
                        batch_checksum_ok
                        and ShardState.verify_manifest(manifest)
                    )
                    migrated_in_batch += migrated
                    active_states[shard_id] = new_states[shard_id]

                handoff["activate_tick"] = tick
                handoff["phase"] = "ACTIVATED"
                handoff["leases_migrated"] = migrated_in_batch
                handoff["checksums_ok"] = batch_checksum_ok
                leases_migrated += migrated_in_batch
                checksums_ok = checksums_ok and batch_checksum_ok
            elif (
                phase == "ACTIVATED"
                and tick >= handoff["activate_tick"] + route_ticks
            ):
                handoff["route_ready_tick"] = tick
                handoff["phase"] = "DONE"

        for shard_id in range(cfg.shard_count):
            state = active_states[shard_id]
            if state.sealed or state.fenced:
                continue

            dispatch_credits[shard_id] += (
                cfg.rate_per_shard_per_second * dt
            )
            while dispatch_credits[shard_id] >= 1.0:
                if not state.has_ready_records():
                    dispatch_credits[shard_id] = 0.0
                    break
                dispatch_credits[shard_id] -= 1.0
                lease = state.issue_lease(
                    now_tick=tick,
                    ttl_ticks=lease_ttl_ticks,
                    consumer_id=f"consumer-{shard_id}",
                )
                if lease is None:
                    dispatch_credits[shard_id] = 0.0
                    break
                heapq.heappush(
                    completion_heap,
                    (
                        tick + service_ticks,
                        shard_id,
                        lease.seq,
                        lease.token,
                        lease.attempt,
                    ),
                )

        if ledger.side_effects >= cfg.total_records:
            finish_tick = tick
            break
        tick += 1

    if finish_tick is None:
        finish_tick = tick

    drain_time = finish_tick * dt
    batch_reports: list[BatchReport] = []
    max_window = 0.0
    max_activation = 0.0
    for handoff in handoffs:
        if handoff["route_ready_tick"] is None or handoff["activate_tick"] is None:
            continue
        activation_seconds = (
            handoff["activate_tick"] - handoff["seal_tick"]
        ) * dt
        window_seconds = (
            handoff["route_ready_tick"] - handoff["seal_tick"]
        ) * dt
        max_window = max(max_window, window_seconds)
        max_activation = max(max_activation, activation_seconds)
        batch_reports.append(
            BatchReport(
                batch_id=handoff["batch_id"],
                shard_ids=list(handoff["shard_ids"]),
                seal_tick=handoff["seal_tick"],
                activate_tick=handoff["activate_tick"],
                route_ready_tick=handoff["route_ready_tick"],
                window_seconds=window_seconds,
                activation_seconds=activation_seconds,
                leases_migrated=handoff["leases_migrated"],
                checksums_ok=handoff["checksums_ok"],
            )
        )

    report = SimulationReport(
        config=cfg.to_dict(),
        drain_time_seconds=drain_time,
        max_switch_window_seconds=max_window,
        max_activation_seconds=max_activation,
        configured_migration_rate_per_second=cfg.migration_rate_per_second,
        observed_records_per_second=cfg.total_records / drain_time
        if drain_time > 0
        else 0.0,
        total_records=cfg.total_records,
        side_effects=ledger.side_effects,
        duplicate_process_calls=ledger.duplicate_process_calls,
        lease_expirations=lease_expirations,
        redeliveries=redeliveries,
        lost_records=max(0, cfg.total_records - ledger.side_effects),
        leases_migrated=leases_migrated,
        manifest_checksums_ok=checksums_ok,
        batches=batch_reports,
    )
    evaluate_report(report)
    return report
