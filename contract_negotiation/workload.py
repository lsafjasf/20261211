"""Concurrent dual-version workload and machine-readable SLO aggregation."""

from __future__ import annotations

import statistics
import threading
import time
from concurrent.futures import ThreadPoolExecutor, as_completed
from dataclasses import asdict, dataclass, field
from datetime import datetime, timezone
from typing import Any

from .protocol import (
    V1,
    V2,
    ContractRecord,
    MissingFieldError,
    SchemaViolation,
    TypeDowngradeError,
    canonical_json,
    frame_from_record,
    record_to_wire,
)
from .session import NegotiationEndpoint, PeerProfile
from .transport import InMemoryTransportPair

NEGOTIATION_DEADLINE_SECONDS = 20.0
PAYLOAD_SIZE_BUDGET_RATIO = 1.15


@dataclass(frozen=True)
class WorkloadConfig:
    routes: int = 12
    records_per_route: int = 100
    alternating_sessions: int = 24
    records_per_alternating_session: int = 20
    handshake_timeout_seconds: float = 10.0
    message_timeout_seconds: float = 5.0
    route_join_timeout_seconds: float = 20.0
    concurrent_workers: int | None = None


@dataclass(frozen=True)
class RouteSpec:
    route_id: str
    pattern: str
    producer_versions: tuple[int, ...]
    consumer_versions: tuple[int, ...]
    records: int


@dataclass
class RouteResult:
    route_id: str
    pattern: str
    producer_versions: list[int]
    consumer_versions: list[int]
    negotiated_version: int | None = None
    negotiation_seconds: float | None = None
    sent_records: int = 0
    received_frames: int = 0
    valid_records: int = 0
    missing_field_violations: int = 0
    type_downgrade_violations: int = 0
    schema_violations: int = 0
    version_pinning_violations: int = 0
    roundtrip_mismatches: int = 0
    unknown_extension_records: int = 0
    unknown_extension_keys: int = 0
    unknown_extension_drops: int = 0
    sent_bytes: int = 0
    size_ratios: list[float] = field(default_factory=list)
    errors: list[str] = field(default_factory=list)

    def to_dict(self) -> dict[str, Any]:
        return asdict(self)


@dataclass
class WorkloadReport:
    config: dict[str, Any]
    started_at: str
    duration_seconds: float
    routes: list[RouteResult]

    def to_dict(self) -> dict[str, Any]:
        return {
            "config": self.config,
            "started_at": self.started_at,
            "duration_seconds": round(self.duration_seconds, 6),
            "routes": [route.to_dict() for route in self.routes],
        }


def extension_values(route_id: str, sequence: int) -> dict[str, Any]:
    extensions: dict[str, Any] = {
        "x-trace-id": f"trace-{route_id}-{sequence:06d}",
        "x-tenant-id": "acme-cn",
        "x-alternating": bool(sequence % 2),
    }
    if sequence % 5 == 0:
        extensions["x-batch-index"] = sequence // 5
    return extensions


def build_event_record(
    route_id: str,
    sequence: int,
    version: int,
) -> ContractRecord:
    event_types = (
        "order.created",
        "payment.captured",
        "shipment.dispatched",
    )
    tags = ("dual-stack",) if sequence % 2 else ("dual-stack", "alternating")
    return ContractRecord(
        record_id=f"ord-{route_id}-{sequence:06d}",
        event_type=event_types[sequence % len(event_types)],
        sequence=sequence,
        amount_minor=1000 + sequence * 7,
        currency="CNY",
        occurred_at="2026-12-11T01:00:00Z",
        contract_version=version,
        tags=tags,
        region="cn-east-1" if version == V2 else None,
        extensions=extension_values(route_id, sequence),
    )


def default_route_specs(config: WorkloadConfig) -> list[RouteSpec]:
    specs: list[RouteSpec] = []
    dual_routes = max(1, config.routes * 5 // 10)
    legacy_consumer_routes = max(1, config.routes * 2 // 10)
    legacy_producer_routes = max(1, config.routes * 2 // 10)
    legacy_only_routes = max(0, config.routes - dual_routes
                             - legacy_consumer_routes - legacy_producer_routes)

    for index in range(dual_routes):
        specs.append(RouteSpec(
            f"dual-dual-{index:03d}",
            "both-dual-negotiate-v2",
            (V2, V1), (V2, V1), config.records_per_route,
        ))
    for index in range(legacy_consumer_routes):
        specs.append(RouteSpec(
            f"dual-producer-legacy-consumer-{index:03d}",
            "legacy-consumer-negotiate-v1",
            (V2, V1), (V1,), config.records_per_route,
        ))
    for index in range(legacy_producer_routes):
        specs.append(RouteSpec(
            f"legacy-producer-dual-consumer-{index:03d}",
            "legacy-producer-negotiate-v1",
            (V1,), (V2, V1), config.records_per_route,
        ))
    for index in range(legacy_only_routes):
        specs.append(RouteSpec(
            f"legacy-legacy-{index:03d}",
            "both-legacy-negotiate-v1",
            (V1,), (V1,), config.records_per_route,
        ))

    for cycle in range(config.alternating_sessions):
        if cycle % 2 == 0:
            specs.append(RouteSpec(
                f"alternating-v2-{cycle:03d}",
                "alternating-dual-session-v2",
                (V2, V1), (V2, V1), config.records_per_alternating_session,
            ))
        else:
            specs.append(RouteSpec(
                f"alternating-v1-{cycle:03d}",
                "alternating-old-consumer-v1",
                (V2, V1), (V1,), config.records_per_alternating_session,
            ))
    return specs


def run_route(spec: RouteSpec, config: WorkloadConfig) -> RouteResult:
    result = RouteResult(
        route_id=spec.route_id,
        pattern=spec.pattern,
        producer_versions=list(spec.producer_versions),
        consumer_versions=list(spec.consumer_versions),
    )
    pair = InMemoryTransportPair.create()
    producer_errors: list[BaseException] = []
    consumer_errors: list[BaseException] = []

    def produce() -> None:
        try:
            endpoint = NegotiationEndpoint(
                pair.client,
                PeerProfile(f"{spec.route_id}.producer", spec.producer_versions),
                timeout_seconds=config.handshake_timeout_seconds,
            )
            negotiation = endpoint.negotiate_as_initiator()
            result.negotiated_version = negotiation.version
            result.negotiation_seconds = negotiation.duration_seconds

            for sequence in range(spec.records):
                record = build_event_record(
                    spec.route_id, sequence, negotiation.version
                )
                frame = frame_from_record(
                    negotiation.session_id, sequence, record
                )
                encoded = frame.encode()
                endpoint.send_frame(frame)
                result.sent_records += 1
                result.sent_bytes += len(encoded)

                if negotiation.version == V2:
                    v1_equivalent = build_event_record(
                        spec.route_id, sequence, V1
                    )
                    v2_payload_bytes = canonical_json(record_to_wire(record))
                    v1_payload_bytes = canonical_json(
                        record_to_wire(v1_equivalent)
                    )
                    result.size_ratios.append(
                        len(v2_payload_bytes) / len(v1_payload_bytes)
                    )
        except BaseException as exc:  # noqa: BLE001 - captured by route outcome
            producer_errors.append(exc)

    def consume() -> None:
        try:
            endpoint = NegotiationEndpoint(
                pair.server,
                PeerProfile(f"{spec.route_id}.consumer", spec.consumer_versions),
                timeout_seconds=config.handshake_timeout_seconds,
            )
            negotiation = endpoint.negotiate_as_responder()

            for sequence in range(spec.records):
                try:
                    message = endpoint.receive_message(
                        config.message_timeout_seconds
                    )
                except MissingFieldError as exc:
                    result.received_frames += 1
                    result.missing_field_violations += 1
                    result.schema_violations += 1
                    result.errors.append(f"missing field seq={sequence}: {exc}")
                    continue
                except TypeDowngradeError as exc:
                    result.received_frames += 1
                    result.type_downgrade_violations += 1
                    result.schema_violations += 1
                    result.errors.append(f"type downgrade seq={sequence}: {exc}")
                    continue
                except SchemaViolation as exc:
                    result.received_frames += 1
                    result.schema_violations += 1
                    result.errors.append(f"schema violation seq={sequence}: {exc}")
                    continue

                result.received_frames += 1
                record = message.record
                if (
                    record.contract_version != negotiation.version
                    or message.frame.contract_version != negotiation.version
                ):
                    result.version_pinning_violations += 1

                expected_extensions = extension_values(spec.route_id, sequence)
                result.unknown_extension_records += 1
                result.unknown_extension_keys += len(record.extensions)
                for key, expected_value in expected_extensions.items():
                    if record.extensions.get(key) != expected_value:
                        result.unknown_extension_drops += 1

                reparsed_frame = frame_from_record(
                    negotiation.session_id, sequence, record
                )
                if reparsed_frame.encode() != message.frame.encode():
                    result.roundtrip_mismatches += 1

                expected_id = f"ord-{spec.route_id}-{sequence:06d}"
                if record.sequence != sequence or record.record_id != expected_id:
                    result.schema_violations += 1
                    result.errors.append(
                        f"identity mismatch seq={sequence} id={record.record_id!r}"
                    )
                else:
                    result.valid_records += 1
        except BaseException as exc:  # noqa: BLE001 - captured by route outcome
            consumer_errors.append(exc)

    consumer_thread = threading.Thread(
        target=consume, name=f"{spec.route_id}-consumer", daemon=True
    )
    producer_thread = threading.Thread(
        target=produce, name=f"{spec.route_id}-producer", daemon=True
    )
    consumer_thread.start()
    producer_thread.start()
    producer_thread.join(config.route_join_timeout_seconds)
    consumer_thread.join(config.route_join_timeout_seconds)

    if producer_thread.is_alive():
        result.errors.append("producer thread exceeded join timeout")
    if consumer_thread.is_alive():
        result.errors.append("consumer thread exceeded join timeout")
    for exc in producer_errors:
        result.errors.append(f"producer {type(exc).__name__}: {exc}")
    for exc in consumer_errors:
        result.errors.append(f"consumer {type(exc).__name__}: {exc}")
    return result


def percentile(values: list[float], ratio: float) -> float | None:
    if not values:
        return None
    ordered = sorted(values)
    index = min(len(ordered) - 1, max(0, int(round(ratio * (len(ordered) - 1)))))
    return ordered[index]


def summarize_workload(report: WorkloadReport) -> dict[str, Any]:
    routes = report.routes
    ratios = [ratio for route in routes for ratio in route.size_ratios]
    negotiations = [
        {
            "route_id": route.route_id,
            "pattern": route.pattern,
            "negotiated_version": route.negotiated_version,
            "negotiation_seconds": route.negotiation_seconds,
            "producer_versions": route.producer_versions,
            "consumer_versions": route.consumer_versions,
        }
        for route in routes
        if route.negotiation_seconds is not None
    ]
    max_negotiation = max(
        (item["negotiation_seconds"] or 0.0 for item in negotiations),
        default=0.0,
    )
    totals = {
        "routes": len(routes),
        "negotiations": len(negotiations),
        "sent_records": sum(route.sent_records for route in routes),
        "received_frames": sum(route.received_frames for route in routes),
        "valid_records": sum(route.valid_records for route in routes),
        "missing_field_violations": sum(
            route.missing_field_violations for route in routes
        ),
        "type_downgrade_violations": sum(
            route.type_downgrade_violations for route in routes
        ),
        "schema_violations": sum(route.schema_violations for route in routes),
        "version_pinning_violations": sum(
            route.version_pinning_violations for route in routes
        ),
        "roundtrip_mismatches": sum(route.roundtrip_mismatches for route in routes),
        "unknown_extension_records": sum(
            route.unknown_extension_records for route in routes
        ),
        "unknown_extension_keys": sum(route.unknown_extension_keys for route in routes),
        "unknown_extension_drops": sum(
            route.unknown_extension_drops for route in routes
        ),
        "route_errors": sum(len(route.errors) for route in routes),
        "sent_bytes": sum(route.sent_bytes for route in routes),
    }
    version_counts: dict[str, int] = {}
    for route in routes:
        key = f"v{route.negotiated_version or 'none'}"
        version_counts[key] = version_counts.get(key, 0) + 1

    size = {
        "paired_v2_vs_v1_samples": len(ratios),
        "mean_ratio": statistics.fmean(ratios) if ratios else None,
        "p95_ratio": percentile(ratios, 0.95),
        "max_ratio": max(ratios) if ratios else None,
        "budget_ratio": PAYLOAD_SIZE_BUDGET_RATIO,
        "within_budget": bool(ratios and max(ratios) <= PAYLOAD_SIZE_BUDGET_RATIO),
    }
    return {
        "duration_seconds": report.duration_seconds,
        "negotiations": negotiations,
        "max_negotiation_seconds": max_negotiation,
        "negotiation_deadline_seconds": NEGOTIATION_DEADLINE_SECONDS,
        "negotiation_within_deadline": max_negotiation <= NEGOTIATION_DEADLINE_SECONDS,
        "version_route_counts": version_counts,
        "totals": totals,
        "payload_size": size,
        "passed": (
            totals["sent_records"] == totals["valid_records"]
            and totals["received_frames"] == totals["sent_records"]
            and totals["missing_field_violations"] == 0
            and totals["type_downgrade_violations"] == 0
            and totals["unknown_extension_drops"] == 0
            and totals["version_pinning_violations"] == 0
            and totals["roundtrip_mismatches"] == 0
            and totals["route_errors"] == 0
            and totals["negotiations"] == len(routes)
            and max_negotiation <= NEGOTIATION_DEADLINE_SECONDS
            and size["within_budget"]
        ),
    }


def run_workload(config: WorkloadConfig | None = None) -> WorkloadReport:
    config = config or WorkloadConfig()
    specs = default_route_specs(config)
    started_at = datetime.now(timezone.utc).isoformat()
    started = time.perf_counter()
    results: list[RouteResult] = []
    worker_count = config.concurrent_workers or len(specs)
    with ThreadPoolExecutor(
        max_workers=worker_count, thread_name_prefix="contract-route"
    ) as executor:
        futures = [executor.submit(run_route, spec, config) for spec in specs]
        for future in as_completed(futures):
            results.append(future.result())

    order = {spec.route_id: index for index, spec in enumerate(specs)}
    results.sort(key=lambda route: order[route.route_id])
    return WorkloadReport(
        config=asdict(config),
        started_at=started_at,
        duration_seconds=time.perf_counter() - started,
        routes=results,
    )
