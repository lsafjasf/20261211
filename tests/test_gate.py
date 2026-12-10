from __future__ import annotations

import copy
import unittest

from object_migration.gate import evaluate


def valid_evidence() -> dict:
    return {
        "migration_id": "m1",
        "objects": {
            "source_count": 1_000_000,
            "target_count": 1_000_000,
            "verified_count": 1_000_000,
            "lost_count": 0,
        },
        "writes": {
            "acknowledged_count": 95_000,
            "source_verified_count": 95_000,
            "target_verified_count": 95_000,
            "lost_acknowledged_count": 0,
        },
        "reads": {"total_count": 2_000_000, "wrong_version_count": 0},
        "switch": {"p100_ms": 4_200},
        "copy_1gib": {
            "size_bytes": 1024**3,
            "p99_ms": 18_000,
            "baseline_p99_ms": 14_000,
        },
        "bandwidth": {"foreground_reserve_ratio": 0.20},
    }


class GateTests(unittest.TestCase):
    def assert_all_pass(self, evidence: dict) -> None:
        results = evaluate(evidence)
        failures = [result for result in results if not result.ok]
        self.assertEqual(failures, [])

    def assert_gate_fails(self, evidence: dict, name: str) -> None:
        results = {result.name: result for result in evaluate(evidence)}
        self.assertFalse(results[name].ok, results[name].detail)

    def test_valid_evidence_passes(self) -> None:
        self.assert_all_pass(valid_evidence())

    def test_object_loss_fails(self) -> None:
        evidence = valid_evidence()
        evidence["objects"]["lost_count"] = 1
        self.assert_gate_fails(evidence, "object_loss")

    def test_incomplete_object_coverage_fails(self) -> None:
        evidence = valid_evidence()
        evidence["objects"]["verified_count"] -= 1
        self.assert_gate_fails(evidence, "object_loss")

    def test_new_write_loss_fails(self) -> None:
        evidence = valid_evidence()
        evidence["writes"]["target_verified_count"] -= 1
        self.assert_gate_fails(evidence, "new_write_loss")

    def test_wrong_version_read_fails(self) -> None:
        evidence = valid_evidence()
        evidence["reads"]["wrong_version_count"] = 1
        self.assert_gate_fails(evidence, "wrong_version_reads")

    def test_switch_over_fifteen_seconds_fails(self) -> None:
        evidence = valid_evidence()
        evidence["switch"]["p100_ms"] = 15_001
        self.assert_gate_fails(evidence, "switch_latency")

    def test_copy_p99_above_ratio_fails(self) -> None:
        evidence = valid_evidence()
        evidence["copy_1gib"]["p99_ms"] = (
            evidence["copy_1gib"]["baseline_p99_ms"] * 1.5 + 1
        )
        self.assert_gate_fails(evidence, "copy_p99")

    def test_smaller_than_one_gib_copy_fails(self) -> None:
        evidence = valid_evidence()
        evidence["copy_1gib"]["size_bytes"] = 1024**3 - 1
        self.assert_gate_fails(evidence, "copy_size")

    def test_insufficient_foreground_reserve_fails(self) -> None:
        evidence = valid_evidence()
        evidence["bandwidth"]["foreground_reserve_ratio"] = 0.199
        self.assert_gate_fails(evidence, "bandwidth_reserve")

    def test_missing_section_is_invalid_evidence(self) -> None:
        evidence = copy.deepcopy(valid_evidence())
        del evidence["copy_1gib"]
        with self.assertRaises(ValueError):
            evaluate(evidence)


if __name__ == "__main__":
    unittest.main()
