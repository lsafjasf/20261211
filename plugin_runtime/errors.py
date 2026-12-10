"""Exception types for the generation-aware plugin runtime."""

from __future__ import annotations


class PluginRuntimeError(Exception):
    """Base class for plugin runtime failures."""


class PluginNotFoundError(PluginRuntimeError):
    """The requested plugin has never been loaded."""


class PluginNotActiveError(PluginRuntimeError):
    """The plugin has no active generation capable of receiving calls."""


class PluginAlreadyActiveError(PluginRuntimeError):
    """A load was attempted while an active generation already exists."""


class CallQueueTimeoutError(PluginRuntimeError):
    """A call could not be admitted or dispatched within its queue budget."""


class CallTimeoutError(PluginRuntimeError):
    """A call did not complete within its caller timeout."""


class PluginLoadError(PluginRuntimeError):
    """A plugin factory or initialization failed."""

    def __init__(self, plugin_id: str, generation_id: int, cause: BaseException):
        self.plugin_id = plugin_id
        self.generation_id = generation_id
        self.cause = cause
        super().__init__(
            f"failed to load plugin {plugin_id!r} generation {generation_id}: {cause!r}"
        )


class UnloadTimeoutError(PluginRuntimeError):
    """Old generation did not reach zero residual resources before deadline."""

    def __init__(self, report: object):
        self.report = report
        super().__init__(f"plugin generation reclamation timed out: {report!r}")


class SwitchTimeoutError(PluginRuntimeError):
    """A generation switch exceeded its bounded wall-clock budget."""


class ResourceCloseError(PluginRuntimeError):
    """One or more tracked handles failed to close."""
