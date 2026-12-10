"""Plugin-facing context and optional base class."""

from __future__ import annotations

from typing import Any, Callable

from .resources import BackgroundTask, TrackedHandle


class PluginContext:
    """Per-generation capability surface passed to plugin lifecycle methods.

    Every resource created through this context is recorded in the current
    generation ledger and is reclaimed when that generation is unloaded.
    """

    def __init__(self, generation: Any) -> None:
        self._generation = generation

    @property
    def plugin_id(self) -> str:
        return self._generation.plugin_id

    @property
    def generation_id(self) -> int:
        return self._generation.generation_id

    @property
    def shutdown_requested(self) -> bool:
        return self._generation.shutdown_event.is_set()

    def wait(self, seconds: float) -> bool:
        """Interruptible wait; returns ``True`` if shutdown was requested."""
        return self._generation.shutdown_event.wait(seconds)

    def open_handle(
        self,
        name: str,
        resource: Any = None,
        closer: Callable[[Any], None] | None = None,
    ) -> TrackedHandle:
        return self._generation.handles.open(name, resource, closer)

    def start_background(
        self,
        name: str,
        target: Callable[..., Any],
        *,
        interval: float | None = None,
        args: tuple[Any, ...] = (),
        kwargs: dict[str, Any] | None = None,
    ) -> BackgroundTask:
        return self._generation.callbacks.start(
            name,
            target,
            interval=interval,
            args=args,
            kwargs=kwargs,
        )

    def metrics(self) -> dict[str, Any]:
        return self._generation.metrics()


class BasePlugin:
    """Convenience base class with safe default lifecycle methods."""

    def initialize(self, context: PluginContext) -> None:
        return None

    def invoke(
        self,
        method: str,
        args: tuple[Any, ...],
        kwargs: dict[str, Any],
        context: PluginContext,
    ) -> Any:
        raise NotImplementedError(f"plugin does not implement method {method!r}")

    def shutdown(self, context: PluginContext) -> None:
        return None
