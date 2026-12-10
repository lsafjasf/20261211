"""Record and table metadata value objects."""

from __future__ import annotations

from dataclasses import dataclass
from typing import Any


@dataclass(frozen=True, slots=True)
class Record:
    """One version of a key in an SSTable.

    ``seq`` is monotonic across writes.  For duplicate keys the largest
    sequence wins.  A deleted record is a tombstone and carries no value.
    """

    key: str
    value: Any
    seq: int
    deleted: bool = False

    @classmethod
    def tombstone(cls, key: str, seq: int) -> "Record":
        return cls(key=key, value=None, seq=seq, deleted=True)

    def to_row(self) -> dict[str, Any]:
        return {
            "key": self.key,
            "value": self.value,
            "seq": self.seq,
            "deleted": self.deleted,
        }

    @classmethod
    def from_row(cls, row: dict[str, Any]) -> "Record":
        return cls(
            key=str(row["key"]),
            value=row.get("value"),
            seq=int(row["seq"]),
            deleted=bool(row.get("deleted", False)),
        )
