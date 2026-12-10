"""Errors raised by the LSM guard store."""


class LSMError(Exception):
    """Base class for store errors."""


class CorruptionError(LSMError):
    """Base class for on-disk corruption."""


class SummaryCorruptionError(CorruptionError):
    """Summary metadata is damaged and cannot be trusted."""


class DataCorruptionError(CorruptionError):
    """Authoritative SSTable data is damaged.

    A lookup that hits this error must never be converted into ``None``.
    Doing so would turn an unreadable record into a false negative.
    """


class BudgetExceededError(LSMError):
    """A configured read or summary budget would be exceeded."""
