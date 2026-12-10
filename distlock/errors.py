class DistlockError(Exception):
    """Base class for all distributed-lock errors."""


class LockContended(DistlockError):
    """Raised when a non-blocking acquire finds the resource already held."""


class LockTimeout(DistlockError):
    """Raised when a blocking acquire cannot succeed within the deadline."""


class BackendFrozen(DistlockError):
    """Raised when a backend is frozen and must not grant new locks."""


class BackendDecommissioned(DistlockError):
    """Raised when a backend has been fully retired."""


class CutoverTimeout(DistlockError):
    """Raised when the old backend cannot drain inside the cutover budget."""


class IllegalPhaseTransition(DistlockError):
    """Raised when a namespace phase transition is not allowed."""
