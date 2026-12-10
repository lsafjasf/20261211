from __future__ import annotations

import contextlib
import io
import json
import sys
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))

from depgraph import (  # noqa: E402
    CYCLE_DETECTED,
    EDGE_LIMIT_EXCEEDED,
    MISSING_NODE,
    DocumentParseError,
    GraphValidationError,
    loads,
    parse_only_text,
)
from depgraph.cli import run_cli  # noqa: E402
from validate_slo import CASE_ORDER, EXPECTATIONS, generate_dag_text  # noqa: E402


CASES_DIR = ROOT / "cases"


class CaseMatrixTests(unittest.TestCase):
    def test_all_named_cases_match_expected_contract(self) -> None:
        self.assertEqual(len(CASE_ORDER), 17)
        for name in CASE_ORDER:
            with self.subTest(name=name):
                text = (CASES_DIR / f"{name}.json").read_text(encoding="utf-8")
                report = loads(text)
                expected = EXPECTATIONS[name]
                self.assertEqual(report.ok, expected["valid"])
                self.assertEqual(report.codes, expected["codes"])
                self.assertEqual(report.cycle_members, expected["cycles"])
                self.assertEqual(report.missing_nodes, expected["missing"])
                self.assertEqual(report.edge_limit_detected, expected["edge"])

    def test_every_case_is_valid_json(self) -> None:
        for path in sorted(CASES_DIR.glob("*.json")):
            with self.subTest(path=path.name):
                json.loads(path.read_text(encoding="utf-8"))


class SchemaNormalizationTests(unittest.TestCase):
    def test_canonical_pair_dag(self) -> None:
        report = loads('{"nodes":["a","b"],"edges":[["a","b"]]}')
        self.assertTrue(report.ok)
        self.assertEqual(report.node_count, 2)
        self.assertEqual(report.edge_count, 1)

    def test_compact_alias_objects(self) -> None:
        text = json.dumps(
            {
                "vertices": [{"id": "a"}, {"id": "b"}],
                "links": [{"from": "a", "to": "b"}, {"src": "a", "dst": "b"}],
            }
        )
        parsed = parse_only_text(text)
        report = loads(text)
        self.assertTrue(report.ok)
        self.assertEqual(parsed.edges, [("a", "b"), ("a", "b")])
        self.assertEqual(parsed.adjacency, [[1, 1], []])

    def test_numeric_ids_become_stable_strings(self) -> None:
        report = loads('{"nodes":[1,2,3],"edges":[[1,2],[2,3]]}')
        self.assertTrue(report.ok)
        self.assertEqual(report.cycle_members, [])
        self.assertEqual(report.node_count, 3)

    def test_dependency_map_implicitly_declares_targets(self) -> None:
        report = loads('{"dependencies":{"1":["2","3"],"2":["3"]}}')
        self.assertTrue(report.ok)
        self.assertEqual(report.declared_node_count, 3)
        self.assertEqual(report.edge_count, 3)

    def test_nested_node_dependencies_are_supported(self) -> None:
        text = {
            "nodes": [
                {"id": "a", "dependencies": ["b"]},
                {"id": "b", "depends_on": ["c"]},
                {"id": "c"},
            ]
        }
        report = loads(json.dumps(text))
        self.assertTrue(report.ok)
        self.assertEqual(report.edge_count, 2)

    def test_malformed_json_raises_document_error(self) -> None:
        with self.assertRaises(DocumentParseError):
            loads("{not json}")


class CycleLocalizationTests(unittest.TestCase):
    def test_self_loop(self) -> None:
        report = loads(CASES_DIR.joinpath("cycle_self_loop.json").read_text())
        self.assertEqual(report.codes, [CYCLE_DETECTED])
        self.assertEqual(report.cycle_members, [["a"]])

    def test_three_node_cycle_ordered_by_declaration(self) -> None:
        report = loads(CASES_DIR.joinpath("cycle_three_nodes.json").read_text())
        self.assertEqual(report.cycle_members, [["a", "b", "c"]])

    def test_numeric_cycle_preserves_declaration_order(self) -> None:
        report = loads(
            '{"nodes":[1,2,10],"edges":[[1,2],[2,10],[10,1]]}'
        )
        self.assertEqual(report.cycle_members, [["1", "2", "10"]])

    def test_scc_excludes_upstream_and_downstream(self) -> None:
        report = loads(CASES_DIR.joinpath("cycle_scc_excludes_downstream.json").read_text())
        self.assertEqual(report.cycle_members, [["b", "c"]])

    def test_multiple_disjoint_sccs_are_ordered(self) -> None:
        report = loads(CASES_DIR.joinpath("cycle_multiple_disjoint.json").read_text())
        self.assertEqual(report.cycle_members, [["a", "b"], ["c", "d"]])

    def test_strict_load_raises_with_report(self) -> None:
        text = CASES_DIR.joinpath("cycle_two_nodes.json").read_text()
        with self.assertRaises(GraphValidationError) as context:
            loads(text, raise_on_invalid=True)
        self.assertIsNotNone(context.exception.report)
        self.assertEqual(context.exception.report.cycle_members, [["a", "b"]])


class MissingNodeTests(unittest.TestCase):
    def test_repeated_missing_node_localized_once_but_issues_preserved(self) -> None:
        report = loads(CASES_DIR.joinpath("missing_repeated_node.json").read_text())
        self.assertEqual(report.missing_nodes, ["ghost"])
        self.assertEqual(report.codes, [MISSING_NODE] * 3)
        self.assertEqual(report.cycle_members, [])

    def test_missing_and_cycle_reported_together_with_stable_order(self) -> None:
        report = loads(CASES_DIR.joinpath("missing_and_cycle_together.json").read_text())
        self.assertEqual(report.codes, [MISSING_NODE, CYCLE_DETECTED])
        self.assertEqual(report.missing_nodes, ["missing"])
        self.assertEqual(report.cycle_members, [["a", "b"]])


class EdgeLimitTests(unittest.TestCase):
    def test_inclusive_boundary_is_valid(self) -> None:
        report = loads(CASES_DIR.joinpath("edge_limit_inclusive_boundary.json").read_text())
        self.assertTrue(report.ok)
        self.assertFalse(report.edge_limit_detected)
        self.assertEqual(report.effective_edge_limit, 1)

    def test_nested_document_limit_alias(self) -> None:
        report = loads(CASES_DIR.joinpath("document_edge_limit_boundary.json").read_text())
        self.assertTrue(report.ok)
        self.assertEqual(report.effective_edge_limit, 2)

    def test_document_limit_and_cycle_are_both_reported(self) -> None:
        report = loads(CASES_DIR.joinpath("edge_limit_from_document.json").read_text())
        self.assertEqual(report.codes, [EDGE_LIMIT_EXCEEDED, CYCLE_DETECTED])
        self.assertTrue(report.edge_limit_detected)
        self.assertEqual(report.cycle_members, [["x", "y", "z"]])

    def test_cli_limit_overrides_document_limit(self) -> None:
        text = CASES_DIR.joinpath("edge_limit_inclusive_boundary.json").read_text()
        with tempfile.NamedTemporaryFile("w", suffix=".json", delete=False) as handle:
            handle.write(text)
            path = handle.name
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            code = run_cli(["validate", path, "--edge-limit", "0"])
        payload = json.loads(output.getvalue())
        self.assertEqual(code, 2)
        self.assertEqual(payload["codes"], [EDGE_LIMIT_EXCEEDED])
        self.assertTrue(payload["edge_limit_detected"])


class CliTests(unittest.TestCase):
    def test_valid_file_prints_report_and_returns_zero(self) -> None:
        path = CASES_DIR / "valid_canonical_dag.json"
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            code = run_cli(["validate", str(path)])
        payload = json.loads(output.getvalue())
        self.assertEqual(code, 0)
        self.assertTrue(payload["ok"])
        self.assertEqual(payload["codes"], [])

    def test_invalid_file_returns_validation_exit_code(self) -> None:
        path = CASES_DIR / "cycle_self_loop.json"
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            code = run_cli(["validate", str(path)])
        payload = json.loads(output.getvalue())
        self.assertEqual(code, 2)
        self.assertEqual(payload["codes"], [CYCLE_DETECTED])
        self.assertEqual(payload["cycle_members"], [["a"]])

    def test_missing_file_returns_read_error(self) -> None:
        stderr = io.StringIO()
        with contextlib.redirect_stderr(stderr):
            code = run_cli(["validate", str(ROOT / "does-not-exist.json")])
        self.assertEqual(code, 1)
        self.assertIn("FILE_READ_ERROR", stderr.getvalue())


class GeneratorTests(unittest.TestCase):
    def test_generated_dag_has_exact_counts_and_forward_edges(self) -> None:
        text = generate_dag_text(37, 250)
        report = loads(text)
        self.assertTrue(report.ok)
        self.assertEqual(report.node_count, 37)
        self.assertEqual(report.edge_count, 250)
        document = json.loads(text)
        for source, target in document["edges"]:
            self.assertLess(int(source[1:]), int(target[1:]))


if __name__ == "__main__":
    unittest.main()
