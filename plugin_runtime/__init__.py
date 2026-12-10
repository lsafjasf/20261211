"""Generation-aware plugin runtime with bounded zero-downtime unloading."""

from .config import RuntimeConfig
from .context import BasePlugin, PluginContext
from .errors import (
    CallQueueTimeoutError,
    CallTimeoutError,
    PluginAlreadyActiveError,
    PluginLoadError,
    PluginNotFoundError,
    PluginNotActiveError,
    PluginRuntimeError,
    ResourceCloseError,
    UnloadTimeoutError,
)
from .model import CallResult, ReclamationReport, SwitchReport
from .runtime import PluginManager, PluginRuntimeClosedError

__version__ = "1.0.0"

__all__ = [
    "BasePlugin",
    "CallQueueTimeoutError",
    "CallResult",
    "CallTimeoutError",
    "PluginAlreadyActiveError",
    "PluginContext",
    "PluginLoadError",
    "PluginManager",
    "PluginNotFoundError",
    "PluginNotActiveError",
    "PluginRuntimeClosedError",
    "PluginRuntimeError",
    "ReclamationReport",
    "ResourceCloseError",
    "RuntimeConfig",
    "SwitchReport",
    "UnloadTimeoutError",
]
