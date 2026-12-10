"""Generation-aware plugin manager with zero-downtime rotation."""

from __future__ import annotations

import threading
from itertools import count
from typing import Any, Callable

from .config import RuntimeConfig
from .context import PluginContext
from .errors import (
    PluginAlreadyActiveError,
    PluginLoadError,
    PluginNotFoundError,
    PluginNotActiveError,
    ResourceCloseError,
    UnloadTimeoutError,
)
from .generation import Generation
from .model import ReclamationReport, SwitchReport

PluginFactory = Callable[[], Any]


class PluginSlot:
    """Mutable routing pointer and per-plugin operation serialization."""

    def __init__(self, plugin_id: str) -> None:
        self.plugin_id = plugin_id
        self.pointer_lock = threading.RLock()
        self.operation_lock = threading.RLock()
        self.current: Generation | None = None


class PluginManager:
    """Loads plugins into generations and rotates/unloads them bounded.

    Routing reads the current generation pointer under a short lock.  Rotation
    constructs and initializes the next generation before swapping the pointer;
    the retired generation is then drained and reclaimed while the new one is
    already serving traffic.
    """

    def __init__(self, config: RuntimeConfig | None = None) -> None:
        self.config = config or RuntimeConfig()
        self._slots: dict[str, PluginSlot] = {}
        self._slots_lock = threading.RLock()
        self._generation_sequence = count(1)
        self._closed = False
        self._close_lock = threading.RLock()

    def load(
        self,
        plugin_id: str,
        factory: PluginFactory | Any,
        *,
        timeout: float | None = None,
    ) -> Generation:
        if self._closed:
            raise PluginRuntimeClosedError("PluginManager is closed")
        slot = self._get_or_create_slot(plugin_id)
        with slot.operation_lock:
            with slot.pointer_lock:
                if slot.current is not None:
                    raise PluginAlreadyActiveError(
                        f"plugin {plugin_id!r} already has generation {slot.current.generation_id}"
                    )
            generation = self._build_generation(plugin_id, factory, timeout)
            generation.activate()
            with slot.pointer_lock:
                slot.current = generation
            return generation

    def reload(
        self,
        plugin_id: str,
        factory: PluginFactory | Any,
        *,
        timeout: float | None = None,
    ) -> SwitchReport:
        if self._closed:
            raise PluginRuntimeClosedError("PluginManager is closed")
        deadline_budget = self.config.switch_timeout_seconds if timeout is None else timeout
        started = _perf_counter()
        deadline = started + deadline_budget
        slot = self._get_or_create_slot(plugin_id)
        with slot.operation_lock:
            old = slot.current
            new_generation = self._build_generation(plugin_id, factory, deadline_budget)
            new_generation.activate()
            with slot.pointer_lock:
                slot.current = new_generation

            activation_seconds = _perf_counter() - started
            old_report: ReclamationReport | None = None
            if old is not None:
                old_report = self._reclaim_or_raise(old, deadline)

            total_seconds = _perf_counter() - started
            return SwitchReport(
                plugin_id=plugin_id,
                old_generation_id=old.generation_id if old is not None else None,
                new_generation_id=new_generation.generation_id,
                activation_seconds=activation_seconds,
                total_seconds=total_seconds,
                old_reclamation=old_report,
            )

    def unload(
        self,
        plugin_id: str,
        *,
        timeout: float | None = None,
    ) -> ReclamationReport:
        if self._closed:
            raise PluginRuntimeClosedError("PluginManager is closed")
        budget = self.config.switch_timeout_seconds if timeout is None else timeout
        deadline = _perf_counter() + budget
        slot = self._get_slot(plugin_id)
        with slot.operation_lock:
            with slot.pointer_lock:
                generation = slot.current
                slot.current = None
            if generation is None:
                raise PluginNotActiveError(f"plugin {plugin_id!r} has no active generation")
            return self._reclaim_or_raise(generation, deadline)

    def call(
        self,
        plugin_id: str,
        method: str,
        args: tuple[Any, ...] = (),
        kwargs: dict[str, Any] | None = None,
        *,
        queue_timeout: float | None = None,
        call_timeout: float | None = None,
    ):
        slot = self._get_slot(plugin_id)
        started = _perf_counter()
        for _ in range(64):
            with slot.pointer_lock:
                generation = slot.current
            if generation is None:
                raise PluginNotActiveError(
                    f"plugin {plugin_id!r} has no active generation"
                )
            try:
                request = generation.submit(
                    method,
                    args,
                    kwargs,
                    queue_timeout,
                )
            except PluginNotActiveError:
                with slot.pointer_lock:
                    latest = slot.current
                if latest is None or latest is generation:
                    raise PluginNotActiveError(
                        f"plugin {plugin_id!r} has no active generation"
                    ) from None
                continue
            return generation.complete(request, call_timeout, started)
        raise PluginNotActiveError(
            f"plugin {plugin_id!r} could not route call after repeated generation switches"
        )

    invoke = call

    def current_generation_id(self, plugin_id: str) -> int | None:
        slot = self._get_slot(plugin_id)
        with slot.pointer_lock:
            return slot.current.generation_id if slot.current else None

    def metrics(self, plugin_id: str) -> dict[str, Any]:
        slot = self._get_slot(plugin_id)
        with slot.pointer_lock:
            generation = slot.current
        if generation is None:
            return {"plugin_id": plugin_id, "current_generation_id": None, "state": "unloaded"}
        return generation.metrics()

    def all_metrics(self) -> dict[str, dict[str, Any]]:
        with self._slots_lock:
            plugin_ids = list(self._slots)
        return {plugin_id: self.metrics(plugin_id) for plugin_id in plugin_ids}

    def close(self) -> list[ReclamationReport]:
        with self._close_lock:
            if self._closed:
                return []
            self._closed = True
            with self._slots_lock:
                slots = list(self._slots.values())
            reports: list[ReclamationReport] = []
            for slot in slots:
                with slot.operation_lock:
                    with slot.pointer_lock:
                        generation = slot.current
                        slot.current = None
                    if generation is not None:
                        reports.append(
                            generation.shutdown(
                                _perf_counter() + self.config.switch_timeout_seconds
                            )
                        )
            return reports

    def _get_or_create_slot(self, plugin_id: str) -> PluginSlot:
        with self._slots_lock:
            slot = self._slots.get(plugin_id)
            if slot is None:
                slot = PluginSlot(plugin_id)
                self._slots[plugin_id] = slot
            return slot

    def _get_slot(self, plugin_id: str) -> PluginSlot:
        with self._slots_lock:
            slot = self._slots.get(plugin_id)
        if slot is None:
            raise PluginNotFoundError(f"plugin {plugin_id!r} is not registered")
        return slot

    def _build_generation(
        self,
        plugin_id: str,
        factory: PluginFactory | Any,
        timeout: float | None,
    ) -> Generation:
        generation_id = next(self._generation_sequence)
        plugin = factory() if callable(factory) else factory
        generation = Generation(plugin_id, generation_id, plugin, self.config)
        context = PluginContext(generation)
        generation.attach_context(context)
        try:
            initialize = getattr(plugin, "initialize", None)
            if callable(initialize):
                initialize(context)
        except Exception as exc:
            report = generation.shutdown(
                _perf_counter()
                + (timeout if timeout is not None else self.config.drain_timeout_seconds)
            )
            if report.handle_close_errors:
                raise ResourceCloseError(report.handle_close_errors) from exc
            raise PluginLoadError(plugin_id, generation_id, exc) from exc
        return generation

    @staticmethod
    def _reclaim_or_raise(
        generation: Generation,
        deadline: float,
    ) -> ReclamationReport:
        report = generation.shutdown(deadline)
        if report.handle_close_errors:
            raise ResourceCloseError(report.handle_close_errors)
        if not report.residual_zero:
            raise UnloadTimeoutError(report)
        return report


class PluginRuntimeClosedError(RuntimeError):
    """Raised when a closed manager is used."""


def _perf_counter() -> float:
    import time

    return time.perf_counter()
