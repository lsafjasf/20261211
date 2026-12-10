"""Executable SLO checks and machine-readable evidence generation."""

from __future__ import annotations

import json
import platform
import statistics
import sys
import time
import traceback
from dataclasses import asdict, dataclass
from datetime import datetime, timezone
from pathlib import Path
from typing import Any, Callable

from .coexistence import (
    DEFAULT_LEGACY_COEXISTENCE_SECONDS,
    CoexistenceWindow,
    VersionRetentionRegistry,
)
from .protocol import (
    V1,
    V2,
    FrameError,
    MissingFieldError,
    NegotiationError,
    SchemaViolation,
    TypeDowngradeError,
    UnknownContractVersion,
    canonical_json,
    decode_message,
    frame_from_record,
    negotiate_versions,
    record_to_wire,
)
from .workload import (
    PAYLOAD_SIZE_BUDGET_RATIO,
    NEGOTIATION_DEADLINE_SECONDS,
    WorkloadConfig,
    build_event_record,
    run_workload,
    summarize_workload,
)


@dataclass
class CheckResult:
    id: str
    title: str
    passed: bool
    duration_seconds: float
    metrics: dict[str, Any]
    error: str | None = None
    traceback: str | None = None

    def to_dict(self) -> dict[str, Any]:
        return asdict(self)


def run_check(check_id: str, title: str, fn: Callable[[], dict[str, Any]]) -> CheckResult:
    started = time.perf_counter()
    try:
        metrics = fn()
    except Exception as exc:  # noqa: BLE001 - report every gate failure
        return CheckResult(
            id=check_id,
            title=title,
            passed=False,
            duration_seconds=time.perf_counter() - started,
            metrics={},
            error=f"{type(exc).__name__}: {exc}",
            traceback=traceback.format_exc(limit=10),
        )
    return CheckResult(
        id=check_id,
        title=title,
        passed=True,
        duration_seconds=time.perf_counter() - started,
        metrics=metrics,
    )


def check_negotiation_rules() -> dict[str, Any]:
    assert negotiate_versions((V2, V1), (V2, V1)) == V2
    assert negotiate_versions((V2, V1), (V1,)) == V1
    assert negotiate_versions((V1,), (V2, V1)) == V1
    assert negotiate_versions((V1,), (V1,)) == V1

    rejected = False
    try:
        negotiate_versions((V2,), (V1,))
    except NegotiationError:
        rejected = True
    assert rejected, "incompatible peers must fail negotiation"
    return {
        "highest_common_selection": "ok",
        "legacy_fallback_selection": "ok",
        "incompatible_negotiation_rejected": True,
    }


def _valid_v2_frame_bytes() -> bytes:
    record = build_event_record("guard", 7, V2)
    return frame_from_record("guard-session", 7, record).encode()


def check_strict_contract() -> dict[str, Any]:
    raw = _valid_v2_frame_bytes()
    message = decode_message(raw, expected_version=V2, expected_session_id="guard-session")
    original = json.loads(raw.decode("utf-8"))
    reparsed = frame_from_record(
        message.frame.session_id,
        message.frame.sequence,
        message.record,
    ).encode()
    assert reparsed == raw, "valid V2 round trip was not byte-stable"
    assert message.record.extensions["x-trace-id"] == "trace-guard-000007"

    v1_wire = dict(original["record"])
    v1_wire["region"] = "cn-east-1"
    v1_envelope = dict(original)
    v1_envelope["contract_version"] = V1
    v1_envelope["record"] = v1_wire
    v1_message = decode_message(
        json.dumps(v1_envelope, separators=(",", ":")).encode(),
        expected_version=V1,
        expected_session_id="guard-session",
    )
    assert v1_message.record.contract_version == V1
    assert v1_message.record.region is None
    assert v1_message.record.extensions["region"] == "cn-east-1"

    missing = dict(original)
    missing_record = dict(original["record"])
    del missing_record["record_id"]
    missing["record"] = missing_record
    missing_cases = 0
    try:
        decode_message(json.dumps(missing).encode(), expected_version=V2)
    except MissingFieldError:
        missing_cases += 1
    assert missing_cases == 1

    type_cases = [
        ("amount_minor", "12345"),
        ("amount_minor", 12345.0),
        ("amount_minor", True),
        ("sequence", "7"),
        ("currency", 156),
        ("tags", ["dual-stack", 1]),
    ]
    type_rejections = 0
    for field_name, bad_value in type_cases:
        bad_envelope = dict(original)
        bad_record = dict(original["record"])
        bad_record[field_name] = bad_value
        bad_envelope["record"] = bad_record
        try:
            decode_message(json.dumps(bad_envelope).encode(), expected_version=V2)
        except TypeDowngradeError:
            type_rejections += 1
        else:
            raise AssertionError(f"type downgrade accepted for {field_name}={bad_value!r}")
    assert type_rejections == len(type_cases)

    pinning_rejections = 0
    try:
        decode_message(raw, expected_version=V1)
    except FrameError:
        pinning_rejections += 1
    try:
        decode_message(raw, expected_session_id="other-session")
    except FrameError:
        pinning_rejections += 1
    assert pinning_rejections == 2

    future_envelope = dict(original)
    future_envelope["contract_version"] = 3
    try:
        decode_message(json.dumps(future_envelope).encode())
    except UnknownContractVersion:
        pass
    else:
        raise AssertionError("unknown contract version was accepted")

    return {
        "valid_roundtrip_byte_stable": True,
        "unknown_extension_preserved": True,
        "v1_does_not_interpret_v2_field": True,
        "missing_field_cases_rejected": missing_cases,
        "type_downgrade_cases_rejected": type_rejections,
        "version_session_pinning_cases_rejected": pinning_rejections,
        "unknown_version_rejected": True,
    }


def check_payload_size_budget() -> dict[str, Any]:
    record_ratios: list[float] = []
    frame_ratios: list[float] = []
    first: dict[str, int] = {}
    for sequence in range(20):
        v1_record = build_event_record("size-probe", sequence, V1)
        v2_record = build_event_record("size-probe", sequence, V2)
        v1_payload = canonical_json(record_to_wire(v1_record))
        v2_payload = canonical_json(record_to_wire(v2_record))
        v1_frame = frame_from_record("size-session", sequence, v1_record).encode()
        v2_frame = frame_from_record("size-session", sequence, v2_record).encode()
        record_ratios.append(len(v2_payload) / len(v1_payload))
        frame_ratios.append(len(v2_frame) / len(v1_frame))
        if sequence == 0:
            first = {
                "v1_record_bytes": len(v1_payload),
                "v2_record_bytes": len(v2_payload),
                "v1_frame_bytes": len(v1_frame),
                "v2_frame_bytes": len(v2_frame),
            }

    record_ratio = max(record_ratios)
    frame_ratio = max(frame_ratios)
    assert record_ratio <= PAYLOAD_SIZE_BUDGET_RATIO, record_ratio
    increase_percent = (record_ratio - 1.0) * 100.0
    return {
        **first,
        "record_size_ratio_max": round(record_ratio, 6),
        "frame_size_ratio_max": round(frame_ratio, 6),
        "record_size_ratio_mean": round(statistics.fmean(record_ratios), 6),
        "size_ratio": round(record_ratio, 6),
        "increase_percent": round(increase_percent, 3),
        "budget_ratio": PAYLOAD_SIZE_BUDGET_RATIO,
        "within_budget": True,
    }


def check_legacy_coexistence() -> dict[str, Any]:
    window = CoexistenceWindow(
        cutover_at=0.0,
        window_seconds=DEFAULT_LEGACY_COEXISTENCE_SECONDS,
    )
    audit = window.boundary_audit()
    assert audit["passed"] is True
    registry = VersionRetentionRegistry(
        legacy_window_seconds=DEFAULT_LEGACY_COEXISTENCE_SECONDS
    )
    deadlines = registry.mark_cutover(active_version=V2, now=100.0)
    assert deadlines[V1] == 700.0
    assert registry.is_available(V1, 699.999)
    assert registry.is_available(V1, 700.0)
    assert not registry.is_available(V1, 700.001)
    return {
        "legacy_version": V1,
        "coexistence_seconds": DEFAULT_LEGACY_COEXISTENCE_SECONDS,
        "coexistence_minutes": DEFAULT_LEGACY_COEXISTENCE_SECONDS / 60.0,
        "boundary_audit": audit,
        "registry_deadline_from_cutover": deadlines[V1],
        "old_consumer_available_for_full_window": True,
    }


def check_concurrent_workload(config: WorkloadConfig) -> dict[str, Any]:
    report = run_workload(config)
    summary = summarize_workload(report)
    if not summary["passed"]:
        details = [
            route.to_dict()
            for route in report.routes
            if route.errors
            or route.missing_field_violations
            or route.type_downgrade_violations
            or route.unknown_extension_drops
            or route.version_pinning_violations
            or route.roundtrip_mismatches
        ]
        raise AssertionError(f"concurrent workload failed: {details[:3]}")
    return summary


def run_validation(
    config: WorkloadConfig | None = None,
    output_path: str | Path | None = None,
) -> dict[str, Any]:
    config = config or WorkloadConfig()
    checks = [
        run_check("negotiation-rules", "Dual-version negotiation selection", check_negotiation_rules),
        run_check("strict-contract", "Strict fields, types, pinning, extensions", check_strict_contract),
        run_check("payload-size", "V2 payload growth within 15%", check_payload_size_budget),
        run_check("legacy-coexistence", "Old consumer retains a 10-minute window", check_legacy_coexistence),
        run_check(
            "concurrent-workload",
            "Concurrent alternating dual-version traffic",
            lambda: check_concurrent_workload(config),
        ),
    ]
    passed = all(check.passed for check in checks)
    report = {
        "report_version": "1.0",
        "generated_at": datetime.now(timezone.utc).isoformat(),
        "environment": {
            "python": sys.version.split()[0],
            "platform": platform.platform(),
            "implementation": platform.python_implementation(),
        },
        "requirements": {
            "negotiation_deadline_seconds": NEGOTIATION_DEADLINE_SECONDS,
            "missing_field_violations_max": 0,
            "type_downgrade_violations_max": 0,
            "unknown_extension_drops_max": 0,
            "legacy_coexistence_seconds": DEFAULT_LEGACY_COEXISTENCE_SECONDS,
            "payload_size_increase_max_ratio": PAYLOAD_SIZE_BUDGET_RATIO,
            "one_negotiated_version_per_record": True,
        },
        "checks": [check.to_dict() for check in checks],
        "passed": passed,
    }
    if output_path is not None:
        path = Path(output_path)
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(
            json.dumps(report, ensure_ascii=False, indent=2, sort_keys=False) + "\n",
            encoding="utf-8",
        )
    return report
