from __future__ import annotations

from dataclasses import dataclass


@dataclass(frozen=True)
class ProcessOutcome:
    key: str
    first_processing: bool
    occurrence: int


class IdempotencyLedger:
    """Models the consumer-side idempotency table or transactional outbox.

    A repeated delivery may call ``process`` again, but the represented side
    effect is applied only on the first occurrence.
    """

    def __init__(self) -> None:
        self._occurrences: dict[str, int] = {}
        self.side_effects = 0
        self.duplicate_process_calls = 0

    def process(self, key: str) -> ProcessOutcome:
        occurrence = self._occurrences.get(key, 0) + 1
        self._occurrences[key] = occurrence
        if occurrence == 1:
            self.side_effects += 1
            return ProcessOutcome(key=key, first_processing=True, occurrence=1)
        self.duplicate_process_calls += 1
        return ProcessOutcome(key=key, first_processing=False, occurrence=occurrence)

    def contains(self, key: str) -> bool:
        return key in self._occurrences

    def unique_keys(self) -> int:
        return len(self._occurrences)

    def assert_exactly_once(self, expected_keys: set[str]) -> None:
        if self.side_effects != len(expected_keys):
            raise AssertionError(
                f"side effects={self.side_effects}, expected={len(expected_keys)}"
            )
        if set(self._occurrences) != expected_keys:
            raise AssertionError("idempotency ledger contains unexpected keys")
