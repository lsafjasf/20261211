from __future__ import annotations

from dataclasses import dataclass, field

from .effects import IdempotentEffectLog
from .migration import copy_record_to_target, replicate_record
from .model import IdempotentRequest, RecordState, ResponseSnapshot
from .protocol import IdempotencyService, VirtualClock, WorkerCrash
from .store import ClusterStore


@dataclass
class CorrectnessReport:
    scenario_count: int
    request_count: int
    physical_effects: int
    duplicate_physical_effects: int
    downstream_dedup_hits: int
    terminal_replays: int
    lease_takeovers: int
    in_flight_waits: int
    succeeded_records: int
    passed: bool
    details: list[str] = field(default_factory=list)

    def as_dict(self) -> dict[str, object]:
        return {
            "scenario_count": self.scenario_count,
            "request_count": self.request_count,
            "physical_effects": self.physical_effects,
            "duplicate_physical_effects": self.duplicate_physical_effects,
            "downstream_dedup_hits": self.downstream_dedup_hits,
            "terminal_replays": self.terminal_replays,
            "lease_takeovers": self.lease_takeovers,
            "in_flight_waits": self.in_flight_waits,
            "succeeded_records": self.succeeded_records,
            "passed": self.passed,
            "details": self.details,
        }


def make_request(index: int) -> IdempotentRequest:
    return IdempotentRequest(
        tenant_id="tenant-40",
        scope="payment",
        method="POST",
        path=f"/v1/orders/{index}",
        body=f'{{"order_id":{index},"amount":100}}'.encode(),
        idempotency_key=f"key-{index:08d}",
        query={"trace": f"trace-{index}"},
        semantic_headers={"Content-Type": "application/json"},
    )


def _operation(body: bytes):
    def invoke() -> bytes:
        return body

    return invoke


def run_correctness_scenarios() -> CorrectnessReport:
    effects = IdempotentEffectLog()
    old_cluster = ClusterStore("old-A")
    new_cluster = ClusterStore("new-B")
    clock = VirtualClock()
    old_service = IdempotencyService(old_cluster, effects, clock, lease_seconds=2.0)
    new_service = IdempotencyService(new_cluster, effects, clock, lease_seconds=2.0)

    details: list[str] = []
    terminal_replays = 0
    takeovers = 0
    waits = 0
    request_count = 0
    succeeded_fingerprints: set[str] = set()

    # Scenario 1: ordinary success, migration copy, replay after cutover.
    request = make_request(1)
    fingerprint = request.fingerprint()
    first = old_service.handle(request, _operation(b"success-1"), "old-worker", now=clock.now())
    assert first.action == "EXECUTED"
    assert first.record.state == RecordState.SUCCEEDED
    replay_old = old_service.handle(request, _operation(b"success-1"), "old-worker", now=clock.now())
    assert replay_old.action == "REPLAY_SUCCEEDED"
    terminal_replays += 1
    copy_record_to_target(old_cluster, new_cluster, fingerprint)
    replay_new = new_service.handle(request, _operation(b"success-1"), "new-worker", now=clock.now())
    assert replay_new.action == "REPLAY_SUCCEEDED"
    terminal_replays += 1
    succeeded_fingerprints.add(fingerprint)
    request_count += 1
    details.append("success_record_replayed_unchanged_after_copy")

    # Scenario 2: crash after downstream effect; B takes over expired lease and
    # reuses the same stable effect token.
    request = make_request(2)
    fingerprint = request.fingerprint()
    physical_before_crash = effects.physical_effect_count
    try:
        old_service.handle(
            request,
            _operation(b"crash-effect-2"),
            "crashed-worker",
            now=clock.now(),
            crash_after_effect=True,
        )
        raise AssertionError("expected WorkerCrash")
    except WorkerCrash:
        pass
    assert effects.physical_effect_count == physical_before_crash + 1
    dedup_hits_before_recovery = effects.downstream_dedup_hits
    copy_record_to_target(old_cluster, new_cluster, fingerprint)
    clock.advance(3.0)
    recovery = new_service.handle(
        request, _operation(b"crash-effect-2"), "recovery-worker", now=clock.now()
    )
    assert recovery.action == "EXECUTED"
    assert recovery.record.state == RecordState.SUCCEEDED
    takeovers += new_service.metrics["claim_takeover"]
    assert effects.physical_effect_count == physical_before_crash + 1
    assert effects.downstream_dedup_hits == dedup_hits_before_recovery + 1
    replay_after_recovery = new_service.handle(
        request, _operation(b"crash-effect-2"), "recovery-worker", now=clock.now()
    )
    assert replay_after_recovery.action == "REPLAY_SUCCEEDED"
    terminal_replays += 1
    succeeded_fingerprints.add(fingerprint)
    request_count += 1
    details.append("crash_after_effect_uses_stable_token_and_no_duplicate")

    # Scenario 3: old worker completes after shard cutover; CDC carries the
    # terminal record to B before the client retry.
    request = make_request(3)
    fingerprint = request.fingerprint()
    claim = old_service.claim_request(request, "old-straggler", now=clock.now())
    assert claim.action == "CLAIM_NEW"
    copy_record_to_target(old_cluster, new_cluster, fingerprint)
    event = effects.apply(request.effect_token(), _operation(b"race-effect-3"))
    completed_old = old_service.complete_success(
        claim.record,
        ResponseSnapshot(200, event.result_body, cached=False, fingerprint=fingerprint),
        now=clock.now() + 1.0,
    )
    assert completed_old.state == RecordState.SUCCEEDED
    replicate_record(old_cluster, new_cluster, fingerprint)
    race_replay = new_service.handle(
        request, _operation(b"race-effect-3"), "new-router", now=clock.now() + 2.0
    )
    assert race_replay.action == "REPLAY_SUCCEEDED"
    assert race_replay.response is not None and race_replay.response.body == b"race-effect-3"
    terminal_replays += 1
    succeeded_fingerprints.add(fingerprint)
    request_count += 1
    details.append("post_cutover_old_completion_replicated_then_replayed")

    # Scenario 4: concurrent duplicate request waits on a valid lease.
    request = make_request(4)
    claim_one = old_service.claim_request(request, "owner-4a", now=clock.now())
    claim_two = old_service.claim_request(request, "owner-4b", now=clock.now() + 0.1)
    assert claim_two.action == "WAIT_IN_FLIGHT"
    waits += 1
    concurrent_event = effects.apply(
        request.effect_token(), _operation(b"concurrent-done")
    )
    old_service.complete_success(
        claim_one.record,
        ResponseSnapshot(
            200,
            concurrent_event.result_body,
            cached=False,
            fingerprint=request.fingerprint(),
        ),
        now=clock.now() + 0.2,
    )
    waited_replay = old_service.claim_request(request, "owner-4b", now=clock.now() + 0.3)
    assert waited_replay.action == "REPLAY_SUCCEEDED"
    terminal_replays += 1
    succeeded_fingerprints.add(request.fingerprint())
    request_count += 1
    details.append("concurrent_claim_waits_and_returns_terminal_response")

    # Scenario 5: transient downstream failure is retryable and then succeeds.
    request = make_request(5)
    transient = old_service.handle(
        request,
        _operation(b"transient-5"),
        "worker-5",
        now=clock.now(),
        fail_downstream_once=True,
    )
    assert transient.action == "RETRYABLE"
    clock.advance(1.0)
    retry = old_service.handle(
        request, _operation(b"transient-5"), "worker-5", now=clock.now()
    )
    assert retry.action == "EXECUTED"
    assert retry.record.state == RecordState.SUCCEEDED
    copy_record_to_target(old_cluster, new_cluster, request.fingerprint())
    retry_replay = new_service.handle(
        request, _operation(b"transient-5"), "worker-5", now=clock.now()
    )
    assert retry_replay.action == "REPLAY_SUCCEEDED"
    terminal_replays += 1
    succeeded_fingerprints.add(request.fingerprint())
    request_count += 1
    details.append("transient_failure_retries_without_second_physical_effect")

    # Property loop: interleaved migration paths for many unique fingerprints.
    for index in range(6, 126):
        request = make_request(index)
        fingerprint = request.fingerprint()
        path = index % 4
        body = f"property-{index}".encode()

        if path == 0:
            result = old_service.handle(request, _operation(body), f"w-{index}", now=clock.now())
            assert result.action == "EXECUTED"
            copy_record_to_target(old_cluster, new_cluster, fingerprint)
            replay = new_service.handle(request, _operation(body), f"b-{index}", now=clock.now())
            assert replay.action == "REPLAY_SUCCEEDED"
            terminal_replays += 1
        elif path == 1:
            try:
                old_service.handle(
                    request, _operation(body), f"crash-{index}", now=clock.now(),
                    crash_after_effect=True,
                )
                raise AssertionError("expected crash")
            except WorkerCrash:
                pass
            copy_record_to_target(old_cluster, new_cluster, fingerprint)
            clock.advance(3.0)
            recovery = new_service.handle(request, _operation(body), f"rec-{index}", now=clock.now())
            assert recovery.action == "EXECUTED"
            takeovers += 1
            replay = new_service.handle(request, _operation(body), f"rec-{index}", now=clock.now())
            assert replay.action == "REPLAY_SUCCEEDED"
            terminal_replays += 1
        elif path == 2:
            claim = old_service.claim_request(request, f"old-{index}", now=clock.now())
            copy_record_to_target(old_cluster, new_cluster, fingerprint)
            event = effects.apply(request.effect_token(), _operation(body))
            old_service.complete_success(
                claim.record,
                ResponseSnapshot(200, event.result_body, fingerprint=fingerprint),
                now=clock.now() + 1.0,
            )
            replicate_record(old_cluster, new_cluster, fingerprint)
            replay = new_service.handle(request, _operation(body), f"new-{index}", now=clock.now() + 2.0)
            assert replay.action == "REPLAY_SUCCEEDED"
            terminal_replays += 1
        else:
            failed = old_service.handle(
                request, _operation(body), f"w-{index}", now=clock.now(),
                fail_downstream_once=True,
            )
            assert failed.action == "RETRYABLE"
            clock.advance(1.0)
            retried = old_service.handle(request, _operation(body), f"w-{index}", now=clock.now())
            assert retried.action == "EXECUTED"
            copy_record_to_target(old_cluster, new_cluster, fingerprint)
            replay = new_service.handle(request, _operation(body), f"b-{index}", now=clock.now())
            assert replay.action == "REPLAY_SUCCEEDED"
            terminal_replays += 1

        succeeded_fingerprints.add(fingerprint)
        request_count += 1

    assert effects.duplicate_physical_effects == 0
    assert effects.physical_effect_count == len(succeeded_fingerprints)
    for fingerprint in succeeded_fingerprints:
        record = new_cluster.get(fingerprint) or old_cluster.get(fingerprint)
        assert record is not None and record.state == RecordState.SUCCEEDED

    return CorrectnessReport(
        scenario_count=len(details) + 120,
        request_count=request_count,
        physical_effects=effects.physical_effect_count,
        duplicate_physical_effects=effects.duplicate_physical_effects,
        downstream_dedup_hits=effects.downstream_dedup_hits,
        terminal_replays=terminal_replays,
        lease_takeovers=takeovers,
        in_flight_waits=waits,
        succeeded_records=len(succeeded_fingerprints),
        passed=True,
        details=details,
    )
