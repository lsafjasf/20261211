#!/usr/bin/env python3
"""End-to-end SLO validator for the generation-aware plugin runtime.

Run:
    python3 validate_slo.py
    python3 validate_slo.py --cycles 24 --buffer-mib 16

The script writes machine-readable evidence to
``artifacts/unload-slo-report.json`` and exits non-zero if any SLO check fails.
"""

from __future__ import annotations

import argparse
import json
import platform
import sys
import threading
import time
import traceback
from datetime import datetime, timezone
from pathlib import Path
from typing import Any, Callable

ROOT = Path(__file__).resolve().parent
if str(ROOT) not in sys.path:
    sys.path.insert(0, str(ROOT))

from examples.resourceful_plugin import ResourcefulPlugin  # noqa: E402
from plugin_runtime import CallQueueTimeoutError, PluginManager, RuntimeConfig  # noqa: E402
from plugin_runtime.memory import (  # noqa: E402
    current_rss_bytes,
    force_gc_rounds,
    release_libc_heap,
)

MI_BYTES = 1024 * 1024


def perf_ms(start: float) -> float:
    return (time.perf_counter() - start) * 1000.0


def run_check(check_id: str, title: str, fn: Callable[[], dict[str, Any]]) -> dict[str, Any]:
    started = time.perf_counter()
    try:
        metrics = fn()
    except Exception as exc:  # noqa: BLE001 - report every validation failure
        return {
            "id": check_id,
            "title": title,
            "passed": False,
            "duration_seconds": time.perf_counter() - started,
            "error": f"{type(exc).__name__}: {exc}",
            "traceback": traceback.format_exc(limit=8),
            "metrics": {},
        }
    return {
        "id": check_id,
        "title": title,
        "passed": True,
        "duration_seconds": time.perf_counter() - started,
        "metrics": metrics,
    }


def run_residual_check() -> dict[str, Any]:
    config = RuntimeConfig(
        queue_timeout_seconds=0.5,
        call_timeout_seconds=3.0,
        call_workers=2,
        queue_capacity=16,
        drain_timeout_seconds=3.0,
        callback_join_timeout_seconds=0.5,
        worker_join_timeout_seconds=0.5,
        switch_timeout_seconds=8.0,
    )
    manager = PluginManager(config)
    plugin = ResourcefulPlugin(buffer_mib=4, tick_interval=0.005)
    try:
        manager.load("residual", plugin)
        time.sleep(0.06)
        ping = manager.call("residual", "ping")
        ticks_before = plugin.tick_count
        assert ticks_before > 0, "background callback did not run before unload"
        assert ping.generation_id == 1

        report = manager.unload("residual")
        assert report.residual_zero, report.as_dict()
        assert report.state == "closed"
        assert report.active_calls_remaining == 0
        assert report.open_handles_remaining == 0
        assert report.background_tasks_remaining == 0
        assert report.active_callbacks_remaining == 0
        assert report.live_managed_threads == 0
        assert plugin.synthetic_handle.closed
        assert plugin.file_object is not None and plugin.file_object.closed
        assert plugin.temp_path is not None and not Path(plugin.temp_path).exists()

        time.sleep(0.12)
        assert plugin.tick_count == ticks_before, "background callback survived unload"
        assert plugin.shutdown_count == 1
        assert manager.metrics("residual")["state"] == "unloaded"

        return {
            "generation_id": report.generation_id,
            "shutdown_ms": round(report.shutdown_seconds * 1000, 3),
            "completed_calls": report.completed_calls,
            "tick_count_before_unload": ticks_before,
            "tick_count_after_settle": plugin.tick_count,
            "residual_calls": report.active_calls_remaining,
            "residual_handles": report.open_handles_remaining,
            "residual_background_tasks": report.background_tasks_remaining,
            "residual_callback_executions": report.active_callbacks_remaining,
            "residual_managed_threads": report.live_managed_threads,
            "real_temp_file_removed": not Path(plugin.temp_path).exists(),
        }
    finally:
        manager.close()


def run_queue_check() -> dict[str, Any]:
    config = RuntimeConfig(
        queue_timeout_seconds=0.5,
        call_timeout_seconds=2.0,
        call_workers=1,
        queue_capacity=4,
        drain_timeout_seconds=2.0,
        switch_timeout_seconds=8.0,
    )
    manager = PluginManager(config)
    errors: list[BaseException] = []
    try:
        manager.load("queue", ResourcefulPlugin(buffer_mib=0, tick_interval=1.0))

        def hold_worker() -> None:
            try:
                manager.call("queue", "slow", args=(0.12,), call_timeout=2.0)
            except BaseException as exc:  # noqa: BLE001
                errors.append(exc)

        holder = threading.Thread(target=hold_worker, name="queue-holder")
        holder.start()
        time.sleep(0.03)

        queued = manager.call("queue", "ping", call_timeout=2.0)
        holder.join(timeout=2.0)
        assert not holder.is_alive()
        assert not errors, [repr(error) for error in errors]
        assert queued.generation_id == 1
        assert queued.queue_wait_ms <= 500.0, queued.queue_wait_ms
        assert queued.queue_wait_ms >= 20.0, queued.queue_wait_ms

        timeout_config = RuntimeConfig(
            queue_timeout_seconds=0.05,
            call_timeout_seconds=2.0,
            call_workers=1,
            queue_capacity=1,
            drain_timeout_seconds=2.0,
        )
        bounded_manager = PluginManager(timeout_config)
        timeout_errors: list[BaseException] = []
        threads: list[threading.Thread] = []
        try:
            bounded_manager.load(
                "bounded-queue",
                ResourcefulPlugin(buffer_mib=0, tick_interval=1.0),
            )

            def slow_call() -> None:
                try:
                    bounded_manager.call(
                        "bounded-queue", "slow", args=(0.22,), call_timeout=2.0
                    )
                except BaseException as exc:  # noqa: BLE001
                    timeout_errors.append(exc)

            for _ in range(2):
                thread = threading.Thread(target=slow_call)
                thread.start()
                threads.append(thread)
                time.sleep(0.02)

            rejected_at = time.perf_counter()
            try:
                bounded_manager.call(
                    "bounded-queue",
                    "ping",
                    queue_timeout=0.03,
                    call_timeout=0.2,
                )
            except CallQueueTimeoutError:
                rejection_ms = perf_ms(rejected_at)
            else:
                raise AssertionError("queue admission was not bounded")

            for thread in threads:
                thread.join(timeout=3.0)
                assert not thread.is_alive()
        finally:
            bounded_manager.close()

        return {
            "observed_queue_wait_ms": round(queued.queue_wait_ms, 3),
            "queue_budget_ms": 500,
            "admission_rejection_ms": round(rejection_ms, 3),
            "queue_timeout_errors_observed": sum(
                isinstance(error, CallQueueTimeoutError) for error in timeout_errors
            ),
        }
    finally:
        manager.close()


def run_generation_boundary_check() -> dict[str, Any]:
    config = RuntimeConfig(
        queue_timeout_seconds=0.5,
        call_timeout_seconds=3.0,
        call_workers=4,
        queue_capacity=128,
        drain_timeout_seconds=3.0,
        switch_timeout_seconds=8.0,
    )
    manager = PluginManager(config)
    try:
        old_plugin = ResourcefulPlugin(buffer_mib=1, tick_interval=0.02)
        new_plugin = ResourcefulPlugin(buffer_mib=1, tick_interval=0.02)
        manager.load("boundary", old_plugin)

        old_result: dict[str, Any] = {}
        old_error: BaseException | None = None

        def slow_old_call() -> None:
            nonlocal old_result, old_error
            try:
                old_result = manager.call(
                    "boundary", "slow", args=(0.22,), call_timeout=3.0
                ).value
            except BaseException as exc:  # noqa: BLE001
                old_error = exc

        slow_thread = threading.Thread(target=slow_old_call, name="old-generation-call")
        slow_thread.start()
        time.sleep(0.05)
        overlap_started = time.perf_counter()
        overlap_switch = manager.reload("boundary", lambda: new_plugin)
        overlap_switch_ms = perf_ms(overlap_started)
        slow_thread.join(timeout=3.0)

        assert old_error is None, repr(old_error)
        assert not slow_thread.is_alive()
        assert overlap_switch.old_generation_id == 1
        assert overlap_switch.new_generation_id == 2
        assert old_result["generation"] == 1
        assert overlap_switch.old_reclamation is not None
        assert overlap_switch.old_reclamation.residual_zero

        new_ping = manager.call("boundary", "ping")
        assert new_ping.generation_id == 2
        assert new_ping.value["generation"] == 2

        seen: list[tuple[int, int]] = []
        errors: list[BaseException] = []
        seen_lock = threading.Lock()
        stop_traffic = threading.Event()

        def traffic() -> None:
            while not stop_traffic.is_set():
                try:
                    result = manager.call("boundary", "ping", call_timeout=2.0)
                    with seen_lock:
                        seen.append((result.generation_id, int(result.value["generation"])))
                except BaseException as exc:  # noqa: BLE001
                    errors.append(exc)

        callers = [threading.Thread(target=traffic, name=f"traffic-{i}") for i in range(4)]
        for caller in callers:
            caller.start()
        time.sleep(0.05)

        switch_count = 8
        for generation_id in range(3, 3 + switch_count):
            report = manager.reload(
                "boundary",
                lambda generation_id=generation_id: ResourcefulPlugin(
                    buffer_mib=0, tick_interval=1.0
                ),
            )
            assert report.new_generation_id == generation_id
            assert report.total_seconds <= 8.0
            assert report.old_reclamation is not None
            assert report.old_reclamation.residual_zero
            time.sleep(0.005)

        stop_traffic.set()
        for caller in callers:
            caller.join(timeout=3.0)
            assert not caller.is_alive()

        assert not errors, [repr(error) for error in errors[:5]]
        assert len(seen) >= 50, len(seen)
        assert all(call_generation == plugin_generation for call_generation, plugin_generation in seen)

        final_report = manager.unload("boundary")
        assert final_report.residual_zero
        return {
            "overlap_old_call_generation": old_result["generation"],
            "overlap_new_call_generation": new_ping.generation_id,
            "overlap_switch_ms": round(overlap_switch_ms, 3),
            "overlap_total_switch_ms": round(overlap_switch.total_seconds * 1000, 3),
            "concurrent_calls_observed": len(seen),
            "concurrent_generation_mismatches": sum(
                call_generation != plugin_generation
                for call_generation, plugin_generation in seen
            ),
            "concurrent_reloads": switch_count,
            "final_residual_calls": final_report.active_calls_remaining,
            "final_residual_handles": final_report.open_handles_remaining,
            "final_residual_threads": final_report.live_managed_threads,
        }
    finally:
        manager.close()


def run_switch_memory_check(cycles: int, buffer_mib: int) -> dict[str, Any]:
    config = RuntimeConfig(
        queue_timeout_seconds=0.5,
        call_timeout_seconds=3.0,
        call_workers=2,
        queue_capacity=64,
        drain_timeout_seconds=3.0,
        callback_join_timeout_seconds=0.5,
        worker_join_timeout_seconds=0.5,
        switch_timeout_seconds=8.0,
        memory_regression_mb=64,
    )
    manager = PluginManager(config)
    try:
        def factory() -> ResourcefulPlugin:
            return ResourcefulPlugin(
                buffer_mib=buffer_mib,
                tick_interval=1.0,
                real_file=False,
            )

        manager.load("switch-memory", factory())
        manager.reload("switch-memory", factory)
        warm_report = manager.unload("switch-memory")
        assert warm_report.residual_zero
        force_gc_rounds(2)
        release_libc_heap()
        time.sleep(0.05)
        rss_baseline = current_rss_bytes()

        manager.load("switch-memory", factory())
        switch_ms: list[float] = []
        activation_ms: list[float] = []
        rss_samples: list[int] = []
        for _ in range(cycles):
            report = manager.reload("switch-memory", factory)
            switch_ms.append(report.total_seconds * 1000.0)
            activation_ms.append(report.activation_seconds * 1000.0)
            assert report.total_seconds <= 8.0, report.as_dict()
            assert report.old_reclamation is not None
            assert report.old_reclamation.residual_zero
            force_gc_rounds(1)
            rss_samples.append(current_rss_bytes())

        final_report = manager.unload("switch-memory")
        assert final_report.residual_zero
        force_gc_rounds(3)
        rss_after_gc = current_rss_bytes()
        heap_trim_result = release_libc_heap()
        time.sleep(0.05)
        rss_after_trim = current_rss_bytes()

        regression_mb = max(0.0, (rss_after_gc - rss_baseline) / MI_BYTES)
        max_switch_ms = max(switch_ms)
        p95_switch_ms = sorted(switch_ms)[max(0, int(round(0.95 * (len(switch_ms) - 1))))]
        assert max_switch_ms <= 8000.0, max_switch_ms
        assert regression_mb <= config.memory_regression_mb, regression_mb

        return {
            "cycles": cycles,
            "plugin_buffer_mib_each_generation": buffer_mib,
            "allocated_and_released_mib_total": cycles * buffer_mib,
            "rss_baseline_mib": round(rss_baseline / MI_BYTES, 3),
            "rss_after_gc_mib": round(rss_after_gc / MI_BYTES, 3),
            "rss_after_heap_trim_mib": round(rss_after_trim / MI_BYTES, 3),
            "rss_peak_during_cycles_mib": round(max(rss_samples) / MI_BYTES, 3),
            "memory_regression_mib": round(regression_mb, 3),
            "memory_regression_limit_mib": config.memory_regression_mb,
            "max_switch_ms": round(max_switch_ms, 3),
            "p95_switch_ms": round(p95_switch_ms, 3),
            "max_activation_ms": round(max(activation_ms), 3),
            "switch_limit_ms": 8000,
            "glibc_heap_trim_return_code": heap_trim_result,
            "final_residual_calls": final_report.active_calls_remaining,
            "final_residual_handles": final_report.open_handles_remaining,
            "final_residual_threads": final_report.live_managed_threads,
        }
    finally:
        manager.close()


def build_report(args: argparse.Namespace) -> dict[str, Any]:
    checks = [
        run_check("residual-zero", "卸载后调用/句柄/回调/线程全部归零", run_residual_check),
        run_check("queue-500ms", "调用排队预算不超过 500 ms 且准入有界", run_queue_check),
        run_check(
            "generation-boundary",
            "并发轮换中每个请求只绑定一个插件代际",
            run_generation_boundary_check,
        ),
        run_check(
            "switch-memory-slo",
            "切换不超过 8 s 且内存回归不超过 64 MiB",
            lambda: run_switch_memory_check(args.cycles, args.buffer_mib),
        ),
    ]
    passed = all(check["passed"] for check in checks)
    return {
        "task": "插件系统无停机卸载与有界回收 SLO",
        "generated_at_utc": datetime.now(timezone.utc).isoformat(),
        "environment": {
            "python": sys.version.split()[0],
            "implementation": platform.python_implementation(),
            "platform": platform.platform(),
            "cwd": str(ROOT),
        },
        "thresholds": {
            "residual_calls": 0,
            "residual_resource_handles": 0,
            "queue_wait_budget_ms": 500,
            "switch_budget_seconds": 8,
            "memory_regression_mib": 64,
        },
        "checks": checks,
        "summary": {
            "passed": passed,
            "total_checks": len(checks),
            "passed_checks": sum(check["passed"] for check in checks),
            "failed_checks": sum(not check["passed"] for check in checks),
        },
    }


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--cycles", type=int, default=20, help="memory/switch cycles")
    parser.add_argument("--buffer-mib", type=int, default=16, help="buffer per generation")
    parser.add_argument(
        "--output",
        type=Path,
        default=ROOT / "artifacts" / "unload-slo-report.json",
        help="JSON report path",
    )
    args = parser.parse_args()

    report = build_report(args)
    args.output.parent.mkdir(parents=True, exist_ok=True)
    args.output.write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")

    print("Plugin unload SLO validation")
    print(f"Report: {args.output}")
    for check in report["checks"]:
        status = "PASS" if check["passed"] else "FAIL"
        print(f"[{status}] {check['id']} - {check['title']} ({check['duration_seconds']:.3f}s)")
        if not check["passed"]:
            print(f"       {check.get('error', 'unknown error')}")
        else:
            metrics = check["metrics"]
            for key in (
                "residual_calls",
                "residual_handles",
                "residual_managed_threads",
                "observed_queue_wait_ms",
                "concurrent_generation_mismatches",
                "max_switch_ms",
                "p95_switch_ms",
                "memory_regression_mib",
            ):
                if key in metrics:
                    print(f"       {key}={metrics[key]}")

    summary = report["summary"]
    print(
        f"SUMMARY {summary['passed_checks']}/{summary['total_checks']} checks passed; "
        f"overall={'PASS' if summary['passed'] else 'FAIL'}"
    )
    return 0 if summary["passed"] else 1


if __name__ == "__main__":
    raise SystemExit(main())
