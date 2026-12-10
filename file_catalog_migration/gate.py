"""Hard-limit migration gate evaluated against a run report.

The gate is a pure function of the report dictionary so tests can prove
every individual limit is detected when violated.
"""

from __future__ import annotations

import json
from dataclasses import dataclass
from pathlib import Path


@dataclass(frozen=True)
class Check:
    name: str
    actual: float
    limit: float
    comparison: str
    unit: str
    passed: bool

    def as_dict(self) -> dict[str, object]:
        return {
            "name": self.name,
            "actual": self.actual,
            "limit": self.limit,
            "comparison": self.comparison,
            "unit": self.unit,
            "passed": self.passed,
        }


# name, report key, comparison, limit, unit
CHECK_SPECS: tuple[tuple[str, str, str, float, str], ...] = (
    ("migration_completed", "completed", "==", 1, "bool"),
    ("full_verification_ok", "verification_ok", "==", 1, "bool"),
    ("metadata_missing", "missing_metadata", "==", 0, "count"),
    ("path_mismatch", "path_mismatches", "==", 0, "count"),
    ("write_failures", "write_failures", "==", 0, "count"),
    ("dual_read_mismatches", "dual_read_mismatches", "==", 0, "count"),
    ("switchover_time", "switch_seconds", "<=", 12.0, "s"),
    ("million_item_query_p99", "query_p99_ms", "<=", 200.0, "ms"),
    ("dual_write_cost_ratio", "dual_cost_ratio", "<=", 1.15, "x"),
    ("temporary_space_ratio", "temp_ratio", "<=", 0.1, "ratio"),
    ("million_item_scale", "catalog_items", ">=", 1_000_000, "items"),
)


def _compare(actual: float, comparison: str, limit: float) -> bool:
    if comparison == "==":
        return actual == limit
    if comparison == "<=":
        return actual <= limit
    if comparison == ">=":
        return actual >= limit
    raise ValueError(f"unsupported comparison: {comparison}")


def evaluate_gate(report: dict[str, object]) -> dict[str, object]:
    checks: list[dict[str, object]] = []
    all_passed = True
    for name, key, comparison, limit, unit in CHECK_SPECS:
        actual = report.get(key)
        if actual is None:
            actual = 0
        actual = float(actual) if not isinstance(actual, bool) else float(int(actual))
        passed = _compare(actual, comparison, limit)
        all_passed = all_passed and passed
        checks.append(
            Check(
                name=name,
                actual=actual,
                limit=limit,
                comparison=comparison,
                unit=unit,
                passed=passed,
            ).as_dict()
        )
    return {"passed": all_passed, "checks": checks}


def print_gate(gate: dict[str, object]) -> None:
    print("MIGRATION GATE")
    for check in gate["checks"]:
        tag = "PASS" if check["passed"] else "FAIL"
        print(
            f"[{tag}] {check['name']:<30} "
            f"{check['actual']:g} {check['comparison']} {check['limit']:g}{check['unit']}"
        )
    print("GATE:", "PASS" if gate["passed"] else "FAIL")


def write_report(report: dict[str, object], path: str | Path) -> Path:
    output = Path(path)
    output.parent.mkdir(parents=True, exist_ok=True)
    output.write_text(json.dumps(report, indent=2, sort_keys=True) + "\n")
    return output
