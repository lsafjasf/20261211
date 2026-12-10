"""Deterministic benchmark scenario with healthy chains and three conflict classes."""

from __future__ import annotations

import random
from dataclasses import dataclass
from typing import Any

from .commitlog import CommitLog
from .model import ConflictKind, Record
from .storage import LSMTree


@dataclass(frozen=True, slots=True)
class ScenarioConfig:
    total_keys: int = 120_000
    conflicts_per_kind: int = 256
    value_size: int = 64
    seed: int = 20261211
    batch_size: int = 128


@dataclass(slots=True)
class Scenario:
    config: ScenarioConfig
    tree: LSMTree
    commit_log: CommitLog
    conflict_keys: list[str]
    conflict_kinds: dict[str, ConflictKind]
    healthy_keys: list[str]


def _record(
    key: str,
    sequence: int,
    value: bytes | None,
    layer: int,
    segment: str,
    committed_at: float,
    suffix: str,
) -> Record:
    return Record(
        key=key,
        sequence=sequence,
        value=value,
        layer=layer,
        segment=segment,
        committed_at=committed_at,
        record_id=f"rec-{key}-{suffix}",
    )


def build_scenario(config: ScenarioConfig | None = None, **overrides: Any) -> Scenario:
    if config is None:
        config = ScenarioConfig(**overrides)
    if config.conflicts_per_kind < 0:
        raise ValueError("conflicts_per_kind must be non-negative")
    conflict_key_count = config.conflicts_per_kind * 3
    if conflict_key_count > config.total_keys:
        raise ValueError("total_keys must cover all injected conflict keys")
    if config.value_size < 0:
        raise ValueError("value_size must be non-negative")

    rng = random.Random(config.seed)
    tree = LSMTree.default_tree()
    commit_log = CommitLog()
    healthy_count = config.total_keys - conflict_key_count
    base_time = 1_796_900_000.0
    healthy_keys: list[str] = []

    for index in range(healthy_count):
        key = f"healthy-{index:07d}"
        value = rng.randbytes(config.value_size)
        sequence = index + 1
        committed_at = base_time + index
        commit_log.commit(key, sequence, value, committed_at, f"commit-{key}")
        layer_index = index % len(tree.layers)
        layer = tree.layers[layer_index]
        table = layer.tables[0]
        table.records.append(
            _record(key, sequence, value, layer.level, table.table_id, committed_at, str(sequence))
        )
        healthy_keys.append(key)

    conflict_keys: list[str] = []
    conflict_kinds: dict[str, ConflictKind] = {}

    def add_sequence_inversion(index: int) -> None:
        key = f"conflict-sequence-{index:04d}"
        old_sequence = 10_000 + index * 10
        new_sequence = old_sequence + 1
        old_value = rng.randbytes(config.value_size)
        new_value = rng.randbytes(config.value_size)
        committed_at = base_time + healthy_count + index
        commit_log.commit(key, new_sequence, new_value, committed_at, f"commit-{key}")
        top = tree.layers[0].tables[0]
        lower = tree.layers[2].tables[0]
        top.records.append(
            _record(key, old_sequence, old_value, 0, top.table_id, committed_at, "stale-top")
        )
        lower.records.append(
            _record(key, new_sequence, new_value, 2, lower.table_id, committed_at, "authoritative-low")
        )
        conflict_keys.append(key)
        conflict_kinds[key] = ConflictKind.SEQUENCE_INVERSION

    def add_payload_divergence(index: int) -> None:
        key = f"conflict-payload-{index:04d}"
        sequence = 20_000 + index * 10
        good_value = rng.randbytes(config.value_size)
        bad_value = bytearray(good_value)
        bad_value[0] ^= 0x5A
        committed_at = base_time + healthy_count + 1_000 + index
        commit_log.commit(key, sequence, good_value, committed_at, f"commit-{key}")
        top = tree.layers[0].tables[0]
        lower = tree.layers[2].tables[0]
        top.records.append(
            _record(key, sequence, bytes(bad_value), 0, top.table_id, committed_at, "bad-top")
        )
        lower.records.append(
            _record(key, sequence, good_value, 2, lower.table_id, committed_at, "good-low")
        )
        conflict_keys.append(key)
        conflict_kinds[key] = ConflictKind.PAYLOAD_DIVERGENCE

    def add_tombstone_conflict(index: int) -> None:
        key = f"conflict-tombstone-{index:04d}"
        live_sequence = 30_000 + index * 10
        deleted_sequence = live_sequence + 1
        live_value = rng.randbytes(config.value_size)
        committed_at = base_time + healthy_count + 2_000 + index
        commit_log.commit(key, deleted_sequence, None, committed_at, f"commit-{key}")
        live_layer = tree.layers[1].tables[0]
        tombstone_layer = tree.layers[2].tables[0]
        live_layer.records.append(
            _record(key, live_sequence, live_value, 1, live_layer.table_id, committed_at, "live-stale")
        )
        tombstone_layer.records.append(
            _record(key, deleted_sequence, None, 2, tombstone_layer.table_id, committed_at, "tombstone-low")
        )
        conflict_keys.append(key)
        conflict_kinds[key] = ConflictKind.TOMBSTONE_CONFLICT

    for index in range(config.conflicts_per_kind):
        add_sequence_inversion(index)
        add_payload_divergence(index)
        add_tombstone_conflict(index)

    for layer in tree.layers:
        for table in layer.tables:
            table.finalize()

    return Scenario(
        config=config,
        tree=tree,
        commit_log=commit_log,
        conflict_keys=conflict_keys,
        conflict_kinds=conflict_kinds,
        healthy_keys=healthy_keys,
    )
