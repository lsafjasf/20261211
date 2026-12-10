from __future__ import annotations

import gc
import threading
import time
import unittest
import weakref
from pathlib import Path
import sys

ROOT = Path(__file__).resolve().parents[1]
if str(ROOT) not in sys.path:
    sys.path.insert(0, str(ROOT))

from examples.resourceful_plugin import ResourcefulPlugin  # noqa: E402
from plugin_runtime import (  # noqa: E402
    CallQueueTimeoutError,
    PluginManager,
    RuntimeConfig,
)


def fast_config(**overrides: object) -> RuntimeConfig:
    values = {
        "queue_timeout_seconds": 0.5,
        "call_timeout_seconds": 3.0,
        "call_workers": 2,
        "queue_capacity": 16,
        "drain_timeout_seconds": 2.0,
        "callback_join_timeout_seconds": 0.5,
        "worker_join_timeout_seconds": 0.5,
        "switch_timeout_seconds": 8.0,
    }
    values.update(overrides)
    return RuntimeConfig(**values)  # type: ignore[arg-type]


class PluginRuntimeTests(unittest.TestCase):
    def setUp(self) -> None:
        self.manager = PluginManager(fast_config())
        self.addCleanup(self.manager.close)

    def test_call_is_bound_to_loaded_generation(self) -> None:
        plugin = ResourcefulPlugin(buffer_mib=1, tick_interval=0.01)
        generation = self.manager.load("echo", plugin)

        result = self.manager.call("echo", "ping")

        self.assertEqual(result.generation_id, generation.generation_id)
        self.assertEqual(result.value["generation"], generation.generation_id)
        self.assertLess(result.queue_wait_ms, 500.0)
        self.assertEqual(plugin.call_count, 1)

    def test_unload_reclaims_calls_handles_callbacks_and_instance(self) -> None:
        plugin = ResourcefulPlugin(buffer_mib=2, tick_interval=0.005)
        plugin_ref = weakref.ref(plugin)
        self.manager.load("resourceful", plugin)

        time.sleep(0.05)
        ticks_before = plugin.tick_count
        self.assertGreater(ticks_before, 0)

        report = self.manager.unload("resourceful")

        self.assertTrue(report.residual_zero, report.as_dict())
        self.assertEqual(report.state, "closed")
        self.assertEqual(report.active_calls_remaining, 0)
        self.assertEqual(report.open_handles_remaining, 0)
        self.assertEqual(report.background_tasks_remaining, 0)
        self.assertEqual(report.active_callbacks_remaining, 0)
        self.assertEqual(report.live_managed_threads, 0)
        self.assertEqual(plugin.shutdown_count, 1)
        self.assertTrue(plugin.stopped)
        self.assertTrue(plugin.synthetic_handle.closed)
        self.assertEqual(plugin.synthetic_handle.close_count, 1)
        self.assertTrue(plugin.file_object.closed)
        self.assertFalse(Path(plugin.temp_path).exists())

        time.sleep(0.08)
        self.assertEqual(plugin.tick_count, ticks_before)
        del plugin
        gc.collect()
        self.assertIsNone(plugin_ref())
        self.assertIsNone(self.manager.current_generation_id("resourceful"))

    def test_reload_routes_new_calls_to_new_generation_without_crossing(self) -> None:
        first = ResourcefulPlugin(buffer_mib=1, tick_interval=0.02)
        second = ResourcefulPlugin(buffer_mib=1, tick_interval=0.02)
        self.manager.load("rotate", first)

        slow_result: dict[str, object] = {}
        slow_error: BaseException | None = None

        def run_slow() -> None:
            nonlocal slow_result, slow_error
            try:
                slow_result = self.manager.call(
                    "rotate", "slow", args=(0.25,), call_timeout=3.0
                ).value
            except BaseException as exc:  # noqa: BLE001
                slow_error = exc

        slow_thread = threading.Thread(target=run_slow, name="slow-old-call")
        slow_thread.start()
        time.sleep(0.05)

        switch = self.manager.reload("rotate", lambda: second)
        slow_thread.join(timeout=3.0)

        self.assertIsNone(slow_error)
        self.assertFalse(slow_thread.is_alive())
        self.assertEqual(switch.old_generation_id, 1)
        self.assertEqual(switch.new_generation_id, 2)
        self.assertLessEqual(switch.total_seconds, 8.0)
        self.assertTrue(switch.old_reclamation.residual_zero)
        self.assertEqual(slow_result["generation"], 1)

        new_result = self.manager.call("rotate", "ping")
        self.assertEqual(new_result.generation_id, 2)
        self.assertEqual(new_result.value["generation"], 2)
        self.assertGreater(second.initialize_count, 0)
        self.assertEqual(first.shutdown_count, 1)

    def test_queued_call_waits_less_than_500ms_budget(self) -> None:
        manager = PluginManager(
            fast_config(call_workers=1, queue_capacity=4, queue_timeout_seconds=0.5)
        )
        self.addCleanup(manager.close)
        plugin = ResourcefulPlugin(buffer_mib=0, tick_interval=1.0)
        manager.load("queue", plugin)

        first: object = None
        first_error: BaseException | None = None

        def run_first() -> None:
            nonlocal first, first_error
            try:
                first = manager.call("queue", "slow", args=(0.18,), call_timeout=2.0)
            except BaseException as exc:  # noqa: BLE001
                first_error = exc

        worker = threading.Thread(target=run_first)
        worker.start()
        time.sleep(0.03)

        queued = manager.call("queue", "ping", call_timeout=2.0)
        worker.join(timeout=2.0)

        self.assertIsNone(first_error)
        self.assertFalse(worker.is_alive())
        self.assertEqual(queued.generation_id, 1)
        self.assertLess(queued.queue_wait_ms, 500.0)
        self.assertGreater(queued.queue_wait_ms, 50.0)

    def test_queue_admission_timeout_is_bounded(self) -> None:
        manager = PluginManager(
            fast_config(call_workers=1, queue_capacity=1, queue_timeout_seconds=0.05)
        )
        self.addCleanup(manager.close)
        manager.load("full", ResourcefulPlugin(buffer_mib=0, tick_interval=1.0))

        errors: list[BaseException] = []
        threads: list[threading.Thread] = []

        def call_slow(delay: float) -> None:
            try:
                manager.call("full", "slow", args=(delay,), call_timeout=2.0)
            except BaseException as exc:  # noqa: BLE001
                errors.append(exc)

        for delay in (0.25, 0.25):
            thread = threading.Thread(target=call_slow, args=(delay,))
            thread.start()
            threads.append(thread)
            time.sleep(0.02)

        with self.assertRaises(CallQueueTimeoutError):
            manager.call(
                "full",
                "ping",
                queue_timeout=0.03,
                call_timeout=0.2,
            )

        for thread in threads:
            thread.join(timeout=3.0)
            self.assertFalse(thread.is_alive())
        self.assertTrue(any(isinstance(error, CallQueueTimeoutError) for error in errors))

    def test_concurrent_reloads_keep_each_request_on_one_generation(self) -> None:
        manager = PluginManager(
            fast_config(call_workers=4, queue_capacity=128, drain_timeout_seconds=3.0)
        )
        self.addCleanup(manager.close)
        manager.load("stress", ResourcefulPlugin(buffer_mib=0, tick_interval=1.0))

        results: list[tuple[int, int]] = []
        errors: list[BaseException] = []
        results_lock = threading.Lock()
        stop = threading.Event()

        def traffic() -> None:
            while not stop.is_set():
                try:
                    result = manager.call("stress", "ping", call_timeout=2.0)
                    with results_lock:
                        results.append(
                            (result.generation_id, int(result.value["generation"]))
                        )
                except BaseException as exc:  # noqa: BLE001
                    errors.append(exc)

        callers = [threading.Thread(target=traffic) for _ in range(4)]
        for caller in callers:
            caller.start()

        switches = 8
        for generation in range(2, switches + 2):
            report = manager.reload(
                "stress",
                lambda generation=generation: ResourcefulPlugin(
                    buffer_mib=0, tick_interval=1.0
                ),
            )
            self.assertEqual(report.new_generation_id, generation)
            self.assertLessEqual(report.total_seconds, 8.0)
            self.assertTrue(report.old_reclamation.residual_zero)
            time.sleep(0.005)

        stop.set()
        for caller in callers:
            caller.join(timeout=3.0)
            self.assertFalse(caller.is_alive())

        self.assertFalse(errors, errors[:3])
        self.assertGreater(len(results), 50)
        self.assertTrue(all(call_generation == plugin_generation for call_generation, plugin_generation in results))

        final_report = manager.unload("stress")
        self.assertTrue(final_report.residual_zero)

    def test_manager_close_reclaims_active_generation_without_explicit_unload(self) -> None:
        manager = PluginManager(fast_config())
        plugin = ResourcefulPlugin(buffer_mib=1, tick_interval=0.005)
        manager.load("shutdown-on-close", plugin)
        time.sleep(0.03)
        self.assertGreater(plugin.tick_count, 0)

        reports = manager.close()

        self.assertEqual(len(reports), 1)
        self.assertTrue(reports[0].residual_zero, reports[0].as_dict())
        self.assertTrue(plugin.stopped)
        self.assertTrue(plugin.synthetic_handle.closed)
        self.assertTrue(plugin.file_object.closed)
        self.assertEqual(manager.close(), [])


if __name__ == "__main__":
    unittest.main(verbosity=2)
