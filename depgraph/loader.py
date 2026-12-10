"""Parsing and normalization for supported dependency graph documents."""

from __future__ import annotations

import json
import math
from pathlib import Path
from typing import Any

from .errors import DocumentParseError
from .model import ParsedGraph
from .validation import build_compact_structure, validate_parsed

NODE_KEYS = ("nodes", "vertices", "node_ids", "nodeIds", "node_list", "components")
EDGE_LIST_KEYS = ("edges", "links", "connections", "relationships", "edge_list")
MAP_KEYS = ("dependencies", "dependency_map", "dependencyMap", "deps", "adjacency")
MAP_FORMAT = {
    "dependencies": "dependency_map",
    "dependency_map": "dependency_map",
    "dependencyMap": "dependency_map",
    "deps": "dependency_map",
    "adjacency": "adjacency_map",
}
NODE_ID_KEYS = ("id", "node_id", "nodeId", "name", "key", "value", "uuid")
SOURCE_KEYS = ("source", "src", "from", "source_id", "sourceId", "start", "u", "parent")
TARGET_KEYS = ("target", "dst", "to", "target_id", "targetId", "end", "v", "child")
CAP_KEYS = (
    "edge_limit", "edgeLimit", "max_edges", "maxEdges", "edge_cap", "edgeCap",
    "max_edge_count", "maximum_edges", "maxEdgeCount",
)
CAP_CONTAINER_KEYS = ("limits", "constraints", "bounds", "policy", "quotas")
NESTED_DEP_KEYS = ("dependencies", "depends_on", "dependsOn", "deps", "adjacent", "neighbors")


def as_text(data: str | bytes | bytearray) -> str:
    if isinstance(data, str):
        return data
    if isinstance(data, (bytes, bytearray)):
        return bytes(data).decode("utf-8")
    raise DocumentParseError("graph document must be text, bytes, or bytearray")


def coerce_node_id(value: Any) -> str:
    if value is None:
        return "null"
    if isinstance(value, bool):
        return "true" if value else "false"
    if isinstance(value, int):
        return str(value)
    if isinstance(value, float):
        if math.isfinite(value) and value.is_integer():
            return str(int(value))
        return repr(value)
    return str(value)


def extract_node_id(value: Any) -> str | None:
    if value is None:
        return None
    if isinstance(value, dict):
        for key in NODE_ID_KEYS:
            if key in value and value[key] is not None:
                return coerce_node_id(value[key])
        return None
    if isinstance(value, (list, tuple)):
        return extract_node_id(value[0]) if value else None
    return coerce_node_id(value)


def normalize_targets(value: Any) -> list[Any]:
    if value is None:
        return []
    if isinstance(value, (list, tuple)):
        return list(value)
    if isinstance(value, dict):
        for key in ("targets", "dependencies", "edges", "neighbors"):
            if key in value:
                return normalize_targets(value[key])
        return [value]
    return [value]


def _endpoint_from_mapping(item: dict[str, Any], keys: tuple[str, ...]) -> str | None:
    for key in keys:
        if key not in item or item[key] is None:
            continue
        endpoint = item[key]
        if isinstance(endpoint, (dict, list, tuple)):
            endpoint_id = extract_node_id(endpoint)
            if endpoint_id is not None:
                return endpoint_id
        else:
            return coerce_node_id(endpoint)
    return None


def edge_pair(item: Any) -> tuple[str, str] | None:
    if isinstance(item, dict):
        pair = item.get("pair")
        if isinstance(pair, (list, tuple)) and len(pair) >= 2:
            first = extract_node_id(pair[0])
            second = extract_node_id(pair[1])
            if first is not None and second is not None:
                return first, second
        source = _endpoint_from_mapping(item, SOURCE_KEYS)
        target = _endpoint_from_mapping(item, TARGET_KEYS)
        if source is not None and target is not None:
            return source, target
        return None
    if isinstance(item, (list, tuple)):
        if len(item) < 2:
            return None
        source = extract_node_id(item[0])
        target = extract_node_id(item[1])
        return (source, target) if source is not None and target is not None else None
    if isinstance(item, str):
        for separator in ("->", "=>", "→"):
            if separator in item:
                left, right = item.split(separator, 1)
                left = left.strip().strip("\"'")
                right = right.strip().strip("\"'")
                if left and right:
                    return left, right
    return None


def _cap_value(value: Any, key: str) -> int | None:
    if value is None:
        return None
    if isinstance(value, bool):
        raise DocumentParseError(f"edge limit {key!r} must be a non-negative integer")
    if isinstance(value, int):
        cap = value
    elif isinstance(value, float) and value.is_integer():
        cap = int(value)
    elif isinstance(value, str) and value.strip().isdigit():
        cap = int(value.strip())
    else:
        raise DocumentParseError(f"edge limit {key!r} must be a non-negative integer")
    if cap < 0:
        raise DocumentParseError(f"edge limit {key!r} must be non-negative")
    return cap


def find_document_edge_limit(doc: dict[str, Any]) -> int | None:
    for key in CAP_KEYS:
        if key in doc:
            cap = _cap_value(doc[key], key)
            if cap is not None:
                return cap
    for container_key in CAP_CONTAINER_KEYS:
        container = doc.get(container_key)
        if isinstance(container, dict):
            for key in CAP_KEYS:
                if key in container:
                    cap = _cap_value(container[key], key)
                    if cap is not None:
                        return cap
    return None

def _parse_canonical_fast(root: dict[str, Any]) -> ParsedGraph | None:
    """Fast one-pass path for explicit node lists and scalar edge pairs."""
    node_records = root.get("nodes")
    edge_records = root.get("edges")
    if not isinstance(node_records, list) or not isinstance(edge_records, list):
        return None

    declared: list[str] = []
    declared_set: set[str] = set()
    node_index: dict[str, int] = {}
    for record in node_records:
        if isinstance(record, dict) and any(key in record for key in NESTED_DEP_KEYS):
            return None
        node_id = extract_node_id(record) if isinstance(record, dict) else coerce_node_id(record)
        if node_id is None or node_id in declared_set:
            continue
        declared_set.add(node_id)
        node_index[node_id] = len(declared)
        declared.append(node_id)

    edges: list[tuple[str, str]] = []
    adjacency: list[list[int]] = [[] for _ in declared]
    indegree = [0] * len(declared)
    observations: list[tuple[int, tuple[str, ...]]] = []

    for edge_index, record in enumerate(edge_records):
        if not isinstance(record, (list, tuple)) or len(record) < 2:
            return None
        source_value, target_value = record[0], record[1]
        if isinstance(source_value, (dict, list, tuple)) or isinstance(target_value, (dict, list, tuple)):
            return None
        source = coerce_node_id(source_value)
        target = coerce_node_id(target_value)
        edges.append((source, target))

        source_index = node_index.get(source)
        target_index = node_index.get(target)
        missing: list[str] = []
        if source_index is None:
            missing.append(source)
        if target_index is None and target not in missing:
            missing.append(target)
        if missing:
            observations.append((edge_index, tuple(missing)))
            continue
        adjacency[source_index].append(target_index)  # type: ignore[index]
        indegree[target_index] += 1  # type: ignore[index]

    return ParsedGraph(
        source_format="edge_pairs",
        declared_nodes=declared,
        edges=edges,
        document_edge_limit=find_document_edge_limit(root),
        raw=root,
        node_index=node_index,
        adjacency=adjacency,
        indegree=indegree,
        missing_observations=observations,
    )


def _root_document(doc: dict[str, Any]) -> dict[str, Any]:
    known_keys = NODE_KEYS + EDGE_LIST_KEYS + MAP_KEYS + CAP_KEYS + CAP_CONTAINER_KEYS
    if any(key in doc for key in known_keys):
        return doc
    wrapped = doc.get("graph")
    return wrapped if isinstance(wrapped, dict) else doc


def parse_document(doc: dict[str, Any]) -> ParsedGraph:
    root = _root_document(doc)
    if not isinstance(root, dict):
        raise DocumentParseError("graph root must be a JSON object")

    fast_report = _parse_canonical_fast(root)
    if fast_report is not None:
        return fast_report

    declared: list[str] = []
    declared_set: set[str] = set()

    def declare(value: Any) -> str | None:
        node_id = extract_node_id(value)
        if node_id is None:
            return None
        if node_id not in declared_set:
            declared_set.add(node_id)
            declared.append(node_id)
        return node_id

    node_records: list[dict[str, Any]] = []
    for key in NODE_KEYS:
        records = root.get(key)
        if not isinstance(records, list):
            continue
        for record in records:
            if isinstance(record, dict):
                node_records.append(record)
            declare(record)

    edges: list[tuple[str, str]] = []
    source_format = "node_edge_document"
    for key in EDGE_LIST_KEYS:
        records = root.get(key)
        if not isinstance(records, list):
            continue
        if key in ("links", "connections", "relationships"):
            source_format = "edge_objects"
        elif records and isinstance(records[0], (list, tuple)):
            source_format = "edge_pairs"
        for record in records:
            pair = edge_pair(record)
            if pair is not None:
                edges.append(pair)

    for key in MAP_KEYS:
        mapping = root.get(key)
        if not isinstance(mapping, dict):
            continue
        source_format = MAP_FORMAT.get(key, "adjacency_map")
        for source, targets in mapping.items():
            source_id = declare(source) or coerce_node_id(source)
            for target in normalize_targets(targets):
                target_id = declare(target) or coerce_node_id(target)
                edges.append((source_id, target_id))

    for record in node_records:
        source_id = extract_node_id(record)
        if source_id is None:
            continue
        for key in NESTED_DEP_KEYS:
            if key not in record:
                continue
            for target in normalize_targets(record[key]):
                target_id = declare(target) or coerce_node_id(target)
                edges.append((source_id, target_id))

    return ParsedGraph(
        source_format=source_format,
        declared_nodes=declared,
        edges=edges,
        document_edge_limit=find_document_edge_limit(root),
        raw=root,
    )


def parse_only_text(data: str | bytes | bytearray) -> ParsedGraph:
    text = as_text(data)
    try:
        document = json.loads(text)
    except json.JSONDecodeError as exc:
        raise DocumentParseError(
            f"invalid JSON at line {exc.lineno} column {exc.colno}: {exc.msg}",
            line=exc.lineno,
            column=exc.colno,
        ) from exc
    if not isinstance(document, dict):
        raise DocumentParseError("dependency graph document must be a JSON object")
    parsed = parse_document(document)
    if not parsed.adjacency:
        build_compact_structure(parsed)
    return parsed


parse_text = parse_only_text


def loads(
    data: str | bytes | bytearray,
    *,
    edge_limit: int | None = None,
    raise_on_invalid: bool = False,
) -> GraphReport:
    parsed = parse_only_text(data)
    report = validate_parsed(parsed, edge_limit=edge_limit)
    if raise_on_invalid and not report.ok:
        from .errors import GraphValidationError

        raise GraphValidationError("dependency graph validation failed", report)
    return report


def load_graph(path: str | Path, *, edge_limit: int | None = None) -> GraphReport:
    return loads(Path(path).read_text(encoding="utf-8"), edge_limit=edge_limit)
