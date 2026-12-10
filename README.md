# Dependency Graph Serialization Validation

Zero-dependency Python loader for serialized dependency graphs. It gives every
document the same validation result for edge caps, missing nodes, and exact
cycle localization.

## Supported Documents

The loader accepts the common serialization shapes used by dependency graphs:

- Canonical node list plus edge pairs:
  `{"nodes": ["a", "b"], "edges": [["a", "b"]]}`
- Edge objects with aliases such as `source/target`, `from/to`, and `src/dst`.
- Compact node records such as `{"id": "a"}` and aliases `vertices` /
  `node_ids`.
- Numeric IDs; identifiers are normalized to stable strings in reports.
- Dependency and adjacency maps:
  `{"dependencies": {"a": ["b", "c"]}}`.
- Nested node dependencies via `dependencies`, `depends_on`, or `adjacent`.

Edge caps are read from `edge_limit`, `max_edges`, `edge_cap`, or nested
`limits` / `constraints` objects. A CLI `--edge-limit` value overrides the
document value. The boundary is inclusive: `edge_count == limit` is valid, and
`edge_count > limit` emits `EDGE_LIMIT_EXCEEDED`.

## Stable Result Contract

`loads(text)` returns a `GraphReport` without raising for semantic problems:

- `ok`: true only when there are no validation issues.
- `codes`: deterministic issue codes in policy order.
- `issues`: one structured diagnostic per occurrence.
- `missing_nodes`: unique undefined node IDs in first-seen order.
- `cycle_members`: exact SCC/self-loop member lists, sorted by declared node
  order; disjoint cycles are ordered by their smallest member.
- `edge_limit_detected`, `edge_count`, `effective_edge_limit`, and schema info.

Codes are `EDGE_LIMIT_EXCEEDED`, `MISSING_NODE`, and `CYCLE_DETECTED`. A
missing endpoint causes that edge to be excluded from cycle construction, so a
phantom node cannot create a false cycle. Multiple diagnostics on one document
are all retained.

## CLI

```bash
python3 -m depgraph.cli validate cases/valid_canonical_dag.json
python3 -m depgraph.cli validate cases/edge_limit_from_document.json
python3 -m depgraph.cli validate graph.json --edge-limit 1000
```

The CLI prints the JSON report to stdout. Exit status is `0` for a valid graph,
`2` when validation finds problems, and `1` for unreadable or malformed input.

## Python API

```python
from depgraph import loads

report = loads(open("cases/cycle_two_nodes.json", encoding="utf-8").read())
print(report.ok)                 # False
print(report.codes)               # ["CYCLE_DETECTED"]
print(report.cycle_members)       # [["a", "b"]]
```

Use `loads(text, raise_on_invalid=True)` when a failed semantic validation
should raise `GraphValidationError`; the exception carries the full report.
`load_graph(path)` reads a UTF-8 file directly, and `parse_only_text(text)`
returns the normalized graph and compact integer adjacency without producing
the final policy report.

## Verification

```bash
python3 -m unittest discover -s tests -v
python3 validate_slo.py
python3 validate_slo.py \
  --nodes 50000 --edges 300000 --repeats 21 --cli-runs 2 \
  --output artifacts/dependency-graph-slo-stress-300k.json
```

The acceptance matrix contains 17 cases: 6 legal graphs, 6 cycle
localizations, 4 missing-node localizations, and 2 edge-cap cases. The current
reports in `artifacts/` record 17/17 case passes and all SLO checks:

- 20,000 nodes / 120,000 edges: validated throughput drop `4.77%`, max CLI
  load `0.133s`, peak RSS `59.82 MiB`.
- 50,000 nodes / 300,000 edges: validated throughput drop `4.36%`, max CLI
  load `0.360s`, peak RSS `119.48 MiB`.

Both scales are within `4.0s` load time, `12%` throughput degradation, and
`192 MiB` memory. The implementation uses only the Python standard library and
requires Python 3.10 or newer.
