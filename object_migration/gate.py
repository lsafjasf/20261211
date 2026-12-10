"""Release gate for object-storage endpoint migration evidence."""

from __future__ import annotations

import argparse
import json
import sys
from dataclasses import dataclass
from pathlib import Path
from typing import Any

SWITCH_DEADLINE_MS = 15_000.0
COPY_SIZE_FLOOR_BYTES = 1024**3
COPY_P99_RATIO_MAX = 1.50
FOREGROUND_RESERVE_MIN = 0.20


@dataclass(frozen=True, slots=True)
class GateResult:
    name: str
    ok: bool
    detail: str


def _number(value: Any, path: str) -> float:
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        raise ValueError(f"{path} must be a number")
    if value < 0:
        raise ValueError(f"{path} must be non-negative")
    return float(value)


def _integer(value: Any, path: str) -> int:
    number = _number(value, path)
    if not number.is_integer():
        raise ValueError(f"{path} must be an integer")
    return int(number)


def _section(data: dict[str, Any], name: str) -> dict[str, Any]:
    value = data.get(name)
    if not isinstance(value, dict):
        raise ValueError(f"{name} must be an object")
    return value


def evaluate(data: dict[str, Any]) -> list[GateResult]:
    """Evaluate one final-migration evidence document."""
    objects = _section(data, "objects")
    writes = _section(data, "writes")
    reads = _section(data, "reads")
    switch = _section(data, "switch")
    copy = _section(data, "copy_1gib")
    bandwidth = _section(data, "bandwidth")

    source_count = _integer(objects.get("source_count"), "objects.source_count")
    target_count = _integer(objects.get("target_count"), "objects.target_count")
    verified_count = _integer(objects.get("verified_count"), "objects.verified_count")
    lost_count = _integer(objects.get("lost_count"), "objects.lost_count")
    objects_ok = (
        source_count > 0
        and lost_count == 0
        and source_count == target_count == verified_count
    )

    writes_acked = _integer(writes.get("acknowledged_count"), "writes.acknowledged_count")
    writes_source = _integer(
        writes.get("source_verified_count"), "writes.source_verified_count"
    )
    writes_target = _integer(
        writes.get("target_verified_count"), "writes.target_verified_count"
    )
    writes_lost = _integer(
        writes.get("lost_acknowledged_count"), "writes.lost_acknowledged_count"
    )
    writes_ok = (
        writes_acked > 0
        and writes_lost == 0
        and writes_source == writes_target == writes_acked
    )

    read_total = _integer(reads.get("total_count"), "reads.total_count")
    wrong_versions = _integer(
        reads.get("wrong_version_count"), "reads.wrong_version_count"
    )
    reads_ok = read_total > 0 and wrong_versions == 0

    switch_p100 = _number(switch.get("p100_ms"), "switch.p100_ms")
    switch_ok = switch_p100 <= SWITCH_DEADLINE_MS

    copy_size = _integer(copy.get("size_bytes"), "copy_1gib.size_bytes")
    copy_p99 = _number(copy.get("p99_ms"), "copy_1gib.p99_ms")
    copy_baseline = _number(
        copy.get("baseline_p99_ms"), "copy_1gib.baseline_p99_ms"
    )
    copy_size_ok = copy_size >= COPY_SIZE_FLOOR_BYTES
    copy_ratio = copy_p99 / copy_baseline if copy_baseline > 0 else float("inf")
    copy_ok = copy_size_ok and copy_ratio <= COPY_P99_RATIO_MAX

    reserve = _number(
        bandwidth.get("foreground_reserve_ratio"),
        "bandwidth.foreground_reserve_ratio",
    )
    bandwidth_ok = reserve >= FOREGROUND_RESERVE_MIN

    return [
        GateResult(
            "object_loss",
            objects_ok,
            f"source={source_count} target={target_count} "
            f"verified={verified_count} lost={lost_count}",
        ),
        GateResult(
            "new_write_loss",
            writes_ok,
            f"acked={writes_acked} source_verified={writes_source} "
            f"target_verified={writes_target} lost={writes_lost}",
        ),
        GateResult(
            "wrong_version_reads",
            reads_ok,
            f"reads={read_total} wrong={wrong_versions}",
        ),
        GateResult(
            "switch_latency",
            switch_ok,
            f"p100={switch_p100:.0f}ms max={SWITCH_DEADLINE_MS:.0f}ms",
        ),
        GateResult(
            "copy_size",
            copy_size_ok,
            f"size={copy_size}B minimum={COPY_SIZE_FLOOR_BYTES}B",
        ),
        GateResult(
            "copy_p99",
            copy_ok,
            f"p99={copy_p99:.0f}ms baseline={copy_baseline:.0f}ms "
            f"ratio={copy_ratio:.3f} max={COPY_P99_RATIO_MAX:.2f}",
        ),
        GateResult(
            "bandwidth_reserve",
            bandwidth_ok,
            f"foreground_reserve={reserve:.1%} "
            f"minimum={FOREGROUND_RESERVE_MIN:.0%}",
        ),
    ]


def load_evidence(path: str | Path) -> dict[str, Any]:
    with open(path, encoding="utf-8") as handle:
        data = json.load(handle)
    if not isinstance(data, dict):
        raise ValueError("evidence root must be an object")
    return data


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        description="Evaluate final object-storage migration evidence."
    )
    parser.add_argument("--evidence", required=True, help="evidence JSON file")
    parser.add_argument(
        "--json", action="store_true", help="emit machine-readable results"
    )
    args = parser.parse_args(argv)
    try:
        results = evaluate(load_evidence(args.evidence))
    except (OSError, ValueError, json.JSONDecodeError) as exc:
        print(f"INVALID EVIDENCE: {exc}", file=sys.stderr)
        return 2

    all_ok = all(result.ok for result in results)
    if args.json:
        print(
            json.dumps(
                {
                    "gate": "PASS" if all_ok else "FAIL",
                    "checks": [
                        {
                            "name": result.name,
                            "ok": result.ok,
                            "detail": result.detail,
                        }
                        for result in results
                    ],
                },
                ensure_ascii=False,
            )
        )
    else:
        for result in results:
            status = "PASS" if result.ok else "FAIL"
            print(f"{status} {result.name}: {result.detail}")
        print("GATE:", "PASS" if all_ok else "FAIL")
    return 0 if all_ok else 1


if __name__ == "__main__":
    raise SystemExit(main())
