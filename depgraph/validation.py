"""Semantic validation: edge caps, missing nodes, and exact cycle members."""

from __future__ import annotations

from .model import (
    CYCLE_DETECTED,
    EDGE_LIMIT_EXCEEDED,
    MISSING_NODE,
    GraphReport,
    Issue,
    ParsedGraph,
)


def find_cycle_members(nodes: list[str], adjacency: list[list[int]]) -> list[list[str]]:
    """Return every nontrivial SCC or self-loop as canonically ordered member IDs."""
    count = len(nodes)
    visited = bytearray(count)
    finish_order: list[int] = []

    for start in range(count):
        if visited[start]:
            continue
        visited[start] = 1
        stack = [start]
        next_index = [0]
        while stack:
            node = stack[-1]
            edge_index = next_index[-1]
            neighbors = adjacency[node]
            if edge_index < len(neighbors):
                neighbor = neighbors[edge_index]
                next_index[-1] = edge_index + 1
                if not visited[neighbor]:
                    visited[neighbor] = 1
                    stack.append(neighbor)
                    next_index.append(0)
            else:
                finish_order.append(node)
                stack.pop()
                next_index.pop()

    reverse: list[list[int]] = [[] for _ in range(count)]
    for source, neighbors in enumerate(adjacency):
        for target in neighbors:
            reverse[target].append(source)

    component = [-1] * count
    components: list[list[int]] = []
    for start in reversed(finish_order):
        if component[start] != -1:
            continue
        component_id = len(components)
        members: list[int] = []
        component[start] = component_id
        stack = [start]
        while stack:
            node = stack.pop()
            members.append(node)
            for neighbor in reverse[node]:
                if component[neighbor] == -1:
                    component[neighbor] = component_id
                    stack.append(neighbor)
        components.append(members)

    self_loops = {
        node for node, neighbors in enumerate(adjacency) if node in neighbors
    }
    cycles: list[tuple[int, list[str]]] = []
    for members in components:
        if len(members) > 1 or any(node in self_loops for node in members):
            ordered_indices = sorted(members)
            cycle_members = [nodes[node] for node in ordered_indices]
            cycles.append((ordered_indices[0], cycle_members))
    cycles.sort(key=lambda cycle: cycle[0])
    return [cycle_members for _, cycle_members in cycles]


def has_cycle_kahn(adjacency: list[list[int]], indegree: list[int]) -> bool:
    """Linear DAG/cycle test for the high-volume valid path."""
    queue = [node for node, degree in enumerate(indegree) if degree == 0]
    head = 0
    processed = 0
    while head < len(queue):
        node = queue[head]
        head += 1
        processed += 1
        for neighbor in adjacency[node]:
            indegree[neighbor] -= 1
            if indegree[neighbor] == 0:
                queue.append(neighbor)
    return processed != len(adjacency)


def build_compact_structure(parsed: ParsedGraph) -> ParsedGraph:
    """Build integer adjacency once and record undefined endpoint observations."""
    node_index = {node_id: index for index, node_id in enumerate(parsed.declared_nodes)}
    adjacency = [[] for _ in parsed.declared_nodes]
    indegree = [0] * len(parsed.declared_nodes)
    observations: list[tuple[int, tuple[str, ...]]] = []

    for edge_index, (source, target) in enumerate(parsed.edges):
        source_index = node_index.get(source)
        target_index = node_index.get(target)
        missing_endpoints: list[str] = []
        if source_index is None:
            missing_endpoints.append(source)
        if target_index is None and target not in missing_endpoints:
            missing_endpoints.append(target)
        if missing_endpoints:
            observations.append((edge_index, tuple(missing_endpoints)))
            continue
        adjacency[source_index].append(target_index)  # type: ignore[index]
        indegree[target_index] += 1  # type: ignore[index]

    parsed.node_index = node_index
    parsed.adjacency = adjacency
    parsed.indegree = indegree
    parsed.missing_observations = observations
    return parsed


def validate_parsed(parsed: ParsedGraph, *, edge_limit: int | None = None) -> GraphReport:
    effective_limit = (
        edge_limit if edge_limit is not None else parsed.document_edge_limit
    )
    edge_count = len(parsed.edges)

    edge_issues: list[Issue] = []
    edge_limit_detected = (
        effective_limit is not None and edge_count > effective_limit
    )
    if edge_limit_detected:
        edge_issues.append(
            Issue(
                code=EDGE_LIMIT_EXCEEDED,
                message=(
                    f"edge count {edge_count} exceeds limit {effective_limit}"
                ),
                actual_edges=edge_count,
                limit=effective_limit,
            )
        )

    missing_issues: list[Issue] = []
    missing_nodes: list[str] = []
    missing_seen: set[str] = set()

    if parsed.adjacency and parsed.node_index:
        adjacency = parsed.adjacency
        kahn_indegree = parsed.indegree.copy()
        observations = parsed.missing_observations
    else:
        build_compact_structure(parsed)
        adjacency = parsed.adjacency
        kahn_indegree = parsed.indegree.copy()
        observations = parsed.missing_observations

    for edge_index, missing_endpoints in observations:
        for node_id in missing_endpoints:
            if node_id not in missing_seen:
                missing_seen.add(node_id)
                missing_nodes.append(node_id)
        missing_issues.append(
            Issue(
                code=MISSING_NODE,
                message=(
                    f"edge {edge_index} references undefined node(s): "
                    + ", ".join(missing_endpoints)
                ),
                nodes=missing_endpoints,
                edge_index=edge_index,
            )
        )

    if has_cycle_kahn(adjacency, kahn_indegree):
        cycle_members = find_cycle_members(parsed.declared_nodes, adjacency)
    else:
        cycle_members = []
    cycle_issues: list[Issue] = [
        Issue(
            code=CYCLE_DETECTED,
            message="dependency cycle: " + " -> ".join(members + [members[0]]),
            nodes=tuple(members),
        )
        for members in cycle_members
    ]

    issues = edge_issues + missing_issues + cycle_issues
    return GraphReport(
        ok=not issues,
        issues=issues,
        cycle_members=cycle_members,
        missing_nodes=missing_nodes,
        edge_limit_detected=edge_limit_detected,
        node_count=len(parsed.declared_nodes),
        declared_node_count=len(parsed.declared_nodes),
        edge_count=edge_count,
        document_edge_limit=parsed.document_edge_limit,
        effective_edge_limit=effective_limit,
        source_format=parsed.source_format,
    )
