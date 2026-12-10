"""Compact in-memory LSM layers with sorted SSTables and logical retirement."""

from __future__ import annotations

from bisect import bisect_left
from dataclasses import dataclass, field
from typing import Iterator

from .model import ConvergenceAction, Record


@dataclass(slots=True)
class SSTable:
    table_id: str
    level: int
    records: list[Record] = field(default_factory=list)
    _keys: list[str] = field(default_factory=list, repr=False)
    _records_by_id: dict[str, Record] = field(default_factory=dict, repr=False)

    def finalize(self) -> None:
        self.records.sort(key=lambda record: (record.key, record.sequence, record.record_id))
        self._keys = [record.key for record in self.records]
        self._records_by_id = {record.record_id: record for record in self.records}

    def add(self, record: Record) -> None:
        self.records.append(record)
        self.finalize()

    def get(self, key: str) -> list[Record]:
        index = bisect_left(self._keys, key)
        result: list[Record] = []
        while index < len(self._keys) and self._keys[index] == key:
            record = self.records[index]
            if not record.retired:
                result.append(record)
            index += 1
        return result

    def active_records(self) -> Iterator[Record]:
        return (record for record in self.records if not record.retired)

    def retire_id(self, record_id: str) -> bool:
        record = self._records_by_id.get(record_id)
        if record is None:
            return False
        record.retired = True
        return True


@dataclass(slots=True)
class Layer:
    level: int
    priority: int
    tables: list[SSTable]

    def candidates(self, key: str) -> list[Record]:
        result: list[Record] = []
        for table in self.tables:
            result.extend(table.get(key))
        return result

    def active_records(self) -> Iterator[Record]:
        for table in self.tables:
            yield from table.active_records()


@dataclass(slots=True)
class CompactionLease:
    tree: "LSMTree"
    owner: str
    acquired_at: float
    released: bool = False

    def release(self) -> None:
        if not self.released:
            self.tree.release_lease(self.owner)
            self.released = True

    def __enter__(self) -> "CompactionLease":
        return self

    def __exit__(self, exc_type, exc, traceback) -> None:
        self.release()


class LSMTree:
    def __init__(self, layers: list[Layer] | None = None) -> None:
        self.layers = sorted(layers or [], key=lambda layer: layer.priority)
        self.convergence_table = SSTable("convergence-local-plan", -1)
        self.convergence_layer = Layer(-1, -1, [self.convergence_table])
        self._leases: dict[str, float] = {}

    @classmethod
    def default_tree(cls) -> "LSMTree":
        layers = [
            Layer(0, 0, [SSTable("memtable-0", 0)]),
            Layer(1, 1, [SSTable("l0-0", 1)]),
            Layer(2, 2, [SSTable("l1-0", 2)]),
            Layer(3, 3, [SSTable("l2-0", 3)]),
        ]
        return cls(layers)

    def candidates(self, key: str) -> list[Record]:
        result = self.convergence_layer.candidates(key)
        for layer in self.layers:
            result.extend(layer.candidates(key))
        return result

    def all_keys(self) -> list[str]:
        keys = {
            record.key
            for layer in self.layers
            for table in layer.tables
            for record in table.records
        }
        keys.update(record.key for record in self.convergence_table.records)
        return sorted(keys)

    def active_key_count(self) -> int:
        return len(self.all_keys())

    def acquire_lease(self, owner: str, now: float) -> CompactionLease:
        if owner in self._leases:
            raise RuntimeError(f"compaction lease already held by {owner}")
        self._leases[owner] = now
        return CompactionLease(self, owner, now)

    def release_lease(self, owner: str) -> None:
        self._leases.pop(owner, None)

    def active_leases(self) -> dict[str, float]:
        return dict(self._leases)

    def apply_convergence(self, action: ConvergenceAction, plan_id: str = "local-convergence-plan") -> Record:
        for record_id in action.superseded_record_ids:
            self.retire_record_id(record_id)

        target = action.target
        existing = self.convergence_table.get(action.key)
        for record in existing:
            record.retired = True

        record = Record(
            key=target.key,
            sequence=target.sequence,
            value=target.value,
            layer=action.convergence_layer,
            segment=self.convergence_table.table_id,
            committed_at=target.committed_at,
            record_id=f"convergence-{plan_id}-{target.key}",
        )
        self.convergence_table.add(record)
        return record

    def retire_record_id(self, record_id: str) -> bool:
        for layer in self.layers:
            for table in layer.tables:
                if table.retire_id(record_id):
                    return True
        return self.convergence_table.retire_id(record_id)
