#!/usr/bin/env python3
"""页驻留预算切换期间的 SLO 门槛判定工具。

在切换窗口内周期性采样五项指标并输出 PASS/FAIL：
  - 请求成功率 >= 99.99%
  - p99 延迟   <= 120 ms
  - RSS        <= 512 MB
  - 后台读取吞吐降幅 <= 30%（相对基线）
  - 页失配 CPU 占比 <= 15%

指标来源二选一：
  --metrics-url  从 HTTP /metrics（Prometheus 文本格式）采样；
  --pid          直接从 /proc/<pid> 采样 RSS 与 majflt（仅本机）。
基线（后台读取吞吐）由 --baseline-file 提供，JSON：{"bg_read_bytes_per_sec": N}。

退出码：全部窗口 PASS 为 0，任一窗口 FAIL 为 1。
"""

from __future__ import annotations

import argparse
import json
import re
import sys
import time
import urllib.request
from dataclasses import dataclass, field

SUCCESS_RATE_MIN = 0.9999
P99_MAX_MS = 120.0
RSS_MAX_BYTES = 512 * 1024 * 1024
BG_THROUGHPUT_MAX_DROP = 0.30
PF_CPU_MAX_RATIO = 0.15


@dataclass
class Sample:
    ts: float
    success_rate: float | None = None
    p99_ms: float | None = None
    rss_bytes: int | None = None
    bg_read_bps: float | None = None
    pagefault_cpu_ratio: float | None = None


@dataclass
class GateResult:
    name: str
    ok: bool
    detail: str


def evaluate(sample: Sample, baseline_bg_bps: float | None) -> list[GateResult]:
    results: list[GateResult] = []
    if sample.success_rate is not None:
        ok = sample.success_rate >= SUCCESS_RATE_MIN
        results.append(GateResult(
            "success_rate", ok,
            f"{sample.success_rate:.5f} (min {SUCCESS_RATE_MIN})"))
    if sample.p99_ms is not None:
        ok = sample.p99_ms <= P99_MAX_MS
        results.append(GateResult(
            "p99_ms", ok, f"{sample.p99_ms:.1f}ms (max {P99_MAX_MS:.0f}ms)"))
    if sample.rss_bytes is not None:
        ok = sample.rss_bytes <= RSS_MAX_BYTES
        mib = sample.rss_bytes / 1024 / 1024
        results.append(GateResult(
            "rss", ok, f"{mib:.1f}MiB (max 512MiB)"))
    if sample.bg_read_bps is not None and baseline_bg_bps:
        drop = 1.0 - sample.bg_read_bps / baseline_bg_bps
        ok = drop <= BG_THROUGHPUT_MAX_DROP
        results.append(GateResult(
            "bg_read_drop", ok,
            f"drop {drop * 100:.1f}% (max {BG_THROUGHPUT_MAX_DROP * 100:.0f}%)"))
    if sample.pagefault_cpu_ratio is not None:
        ok = sample.pagefault_cpu_ratio <= PF_CPU_MAX_RATIO
        results.append(GateResult(
            "pagefault_cpu", ok,
            f"{sample.pagefault_cpu_ratio * 100:.1f}% (max 15%)"))
    return results


_METRIC_RE = re.compile(
    r"^([a-zA-Z_:][a-zA-Z0-9_:]*)(?:\{[^}]*\})?\s+([0-9.eE+-]+)$")


def parse_prometheus(text: str) -> dict[str, float]:
    metrics: dict[str, float] = {}
    for line in text.splitlines():
        if not line or line.startswith("#"):
            continue
        match = _METRIC_RE.match(line.strip())
        if match:
            metrics[match.group(1)] = float(match.group(2))
    return metrics


def sample_from_metrics_url(url: str) -> Sample:
    with urllib.request.urlopen(url, timeout=5) as resp:
        metrics = parse_prometheus(resp.read().decode())
    total = metrics.get("http_requests_total", 0.0)
    errors = metrics.get("http_requests_errors_total", 0.0)
    success_rate = (total - errors) / total if total > 0 else None
    return Sample(
        ts=time.time(),
        success_rate=success_rate,
        p99_ms=metrics.get("http_request_duration_p99_seconds", 0.0) * 1000.0
        or None,
        rss_bytes=int(metrics.get("process_resident_memory_bytes", 0)) or None,
        bg_read_bps=metrics.get("bg_read_bytes_per_second") or None,
        pagefault_cpu_ratio=metrics.get("pagefault_cpu_ratio") or None,
    )


def read_proc_stat(pid: int) -> tuple[int, int, int]:
    """返回 (majflt, utime+stime ticks, rss_bytes)。"""
    with open(f"/proc/{pid}/stat") as fh:
        parts = fh.read().rsplit(")", 1)[1].split()
    majflt = int(parts[9])   # field 12 overall
    utime = int(parts[11])   # field 14
    stime = int(parts[12])   # field 15
    rss_pages = int(parts[21])  # field 24
    return majflt, utime + stime, rss_pages * 4096


def sample_from_pid(pid: int, prev: tuple[int, int, float] | None,
                    majflt_cpu_cost_s: float) -> Sample:
    majflt, cpu_ticks, rss = read_proc_stat(pid)
    now = time.time()
    pf_ratio = None
    if prev is not None:
        d_majflt = majflt - prev[0]
        d_cpu_s = (cpu_ticks - prev[1]) / 100.0  # 假设 USER_HZ=100
        # majflt 处理时间 ≈ 次缺页数 × 单次缺页平均内核开销
        pf_cpu_s = d_majflt * majflt_cpu_cost_s
        window_cpu_s = max(d_cpu_s, 1e-9)
        pf_ratio = min(pf_cpu_s / (window_cpu_s + pf_cpu_s), 1.0) \
            if d_majflt >= 0 else None
    sample = Sample(ts=now, rss_bytes=rss, pagefault_cpu_ratio=pf_ratio)
    sample._proc_state = (majflt, cpu_ticks, now)  # type: ignore[attr-defined]
    return sample


def load_baseline(path: str | None) -> float | None:
    if not path:
        return None
    with open(path) as fh:
        data = json.load(fh)
    return float(data["bg_read_bytes_per_sec"])


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__,
                                     formatter_class=argparse.RawDescriptionHelpFormatter)
    src = parser.add_mutually_exclusive_group(required=True)
    src.add_argument("--metrics-url", help="Prometheus /metrics 地址")
    src.add_argument("--pid", type=int, help="本机进程 PID（读 /proc）")
    parser.add_argument("--baseline-file", help="基线 JSON 文件路径")
    parser.add_argument("--interval", type=float, default=10.0,
                        help="采样间隔秒数（默认 10）")
    parser.add_argument("--windows", type=int, default=6,
                        help="采样窗口数，达到后汇总退出（默认 6）")
    parser.add_argument("--majflt-cpu-cost-ms", type=float, default=0.5,
                        help="单次主缺页平均 CPU 开销毫秒（默认 0.5）")
    args = parser.parse_args()

    baseline = load_baseline(args.baseline_file)
    prev_state: tuple[int, int, float] | None = None
    majflt_cost = args.majflt_cpu_cost_ms / 1000.0
    all_ok = True

    for window in range(args.windows):
        if args.metrics_url:
            sample = sample_from_metrics_url(args.metrics_url)
        else:
            sample = sample_from_pid(args.pid, prev_state, majflt_cost)
            prev_state = sample._proc_state  # type: ignore[attr-defined]
        results = evaluate(sample, baseline)
        for r in results:
            status = "PASS" if r.ok else "FAIL"
            print(f"[w{window + 1}] {status} {r.name}: {r.detail}", flush=True)
            all_ok = all_ok and r.ok
        if window + 1 < args.windows:
            time.sleep(args.interval)

    print("GATE:", "PASS" if all_ok else "FAIL")
    return 0 if all_ok else 1


if __name__ == "__main__":
    sys.exit(main())
