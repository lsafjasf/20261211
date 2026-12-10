import unittest

from file_catalog_migration.gate import CHECK_SPECS, evaluate_gate


def passing_report() -> dict[str, object]:
    return {
        "completed": True,
        "verification_ok": True,
        "missing_metadata": 0,
        "path_mismatches": 0,
        "write_failures": 0,
        "dual_read_mismatches": 0,
        "switch_seconds": 3.94,
        "query_p99_ms": 0.031,
        "dual_cost_ratio": 1.06,
        "temp_ratio": 0.002,
        "catalog_items": 1_000_000,
    }


class GateTests(unittest.TestCase):
    def test_all_hard_limits_pass_at_million_scale(self):
        gate = evaluate_gate(passing_report())
        self.assertTrue(gate["passed"])
        self.assertEqual(len(gate["checks"]), len(CHECK_SPECS))
        for check in gate["checks"]:
            self.assertTrue(check["passed"], check["name"])

    def test_each_hard_limit_failure_is_detected(self):
        failures = {
            "completed": False,
            "verification_ok": False,
            "missing_metadata": 1,
            "path_mismatches": 1,
            "write_failures": 1,
            "dual_read_mismatches": 1,
            "switch_seconds": 12.01,
            "query_p99_ms": 200.01,
            "dual_cost_ratio": 1.16,
            "temp_ratio": 0.11,
            "catalog_items": 999_999,
        }
        for key, bad_value in failures.items():
            report = passing_report()
            report[key] = bad_value
            gate = evaluate_gate(report)
            self.assertFalse(gate["passed"], key)
            failed_names = [
                check["name"] for check in gate["checks"] if not check["passed"]
            ]
            self.assertTrue(failed_names, key)

    def test_million_scale_check(self):
        report = passing_report()
        report["catalog_items"] = 1_000_000
        self.assertTrue(evaluate_gate(report)["passed"])
        report["catalog_items"] = 999_999
        gate = evaluate_gate(report)
        scale_check = next(
            check for check in gate["checks"]
            if check["name"] == "million_item_scale"
        )
        self.assertFalse(scale_check["passed"])


if __name__ == "__main__":
    unittest.main()
