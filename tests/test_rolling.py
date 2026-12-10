"""End-to-end verification of signal ownership handover over 100 swaps.

Runs the master as a subprocess, hammers it with client requests and a
CPU sampler, performs 100 rolling generational swaps while injecting
reload / pause / resume signals, then asserts the acceptance criteria.
"""

from __future__ import annotations

import json
import os
import re
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time

REPO_ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
ROUNDS = 100
WORKERS_PER_GEN = 2
MAX_SWITCHOVER_S = 2.0
MAX_CPU_CORES = 1.5
MAX_INTERRUPTION_S = 0.1
HZ = os.sysconf("SC_CLK_TCK")


class JournalTailer:
    def __init__(self, path):
        self.path = path
        self.offset = 0
        self.events = []
        self.lock = threading.Lock()

    def poll(self):
        with self.lock:
            try:
                with open(self.path, "r") as fh:
                    fh.seek(self.offset)
                    chunk = fh.read()
            except FileNotFoundError:
                return
            # Only consume up to the last newline; a concurrent writer may
            # leave a partially visible final line.
            last_nl = chunk.rfind("\n")
            if last_nl < 0:
                return
            self.offset += last_nl + 1
            for line in chunk.splitlines():
                line = line.strip()
                if line:
                    try:
                        self.events.append(json.loads(line))
                    except json.JSONDecodeError:
                        pass

    def wait_for(self, pred, timeout, desc=""):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            self.poll()
            with self.lock:
                matches = [e for e in self.events if pred(e)]
            if matches:
                return matches
            time.sleep(0.005)
        raise TimeoutError(f"timed out waiting for: {desc}")


def _read_jiffies(pid):
    try:
        with open(f"/proc/{pid}/stat") as fh:
            data = fh.read()
        rest = data[data.rindex(")") + 2:].split()
        return int(rest[11]) + int(rest[12])
    except (FileNotFoundError, ValueError, IndexError):
        return None


class CpuSampler(threading.Thread):
    def __init__(self, master_pid):
        super().__init__(daemon=True)
        self.master_pid = master_pid
        self.stop_flag = threading.Event()
        self.peak = 0.0

    def _pids(self):
        pids = {self.master_pid}
        for name in os.listdir("/proc"):
            if not name.isdigit():
                continue
            try:
                with open(f"/proc/{name}/cmdline", "rb") as fh:
                    if b"genserver.worker" in fh.read():
                        pids.add(int(name))
            except (FileNotFoundError, PermissionError):
                continue
        return pids

    def run(self):
        prev_t = time.monotonic()
        prev_total = None
        while not self.stop_flag.is_set():
            total = 0
            for pid in self._pids():
                jiffies = _read_jiffies(pid)
                if jiffies is not None:
                    total += jiffies
            now = time.monotonic()
            if prev_total is not None:
                dt = now - prev_t
                if dt > 0:
                    cores = (total - prev_total) / (HZ * dt)
                    self.peak = max(self.peak, cores)
            prev_total = total
            prev_t = now
            self.stop_flag.wait(0.025)


class LoadClient(threading.Thread):
    def __init__(self, port):
        super().__init__(daemon=True)
        self.port = port
        self.stop_flag = threading.Event()
        self.success_times = []
        self.failures = 0
        self.gens_seen = set()
        self.last_gen = None

    def run(self):
        while not self.stop_flag.is_set():
            try:
                conn = socket.create_connection(("127.0.0.1", self.port), timeout=2.0)
                conn.sendall(b"GET / HTTP/1.1\r\nHost: x\r\n\r\n")
                data = b""
                while b"\r\n\r\n" not in data:
                    chunk = conn.recv(4096)
                    if not chunk:
                        break
                    data += chunk
                conn.close()
                match = re.search(rb"gen=(\d+)", data)
                if match:
                    gen = int(match.group(1))
                    self.gens_seen.add(gen)
                    self.last_gen = gen
                    self.success_times.append(time.monotonic())
                else:
                    self.failures += 1
            except OSError:
                self.failures += 1
            time.sleep(0.001)

    def max_gap(self):
        if len(self.success_times) < 2:
            return float("inf")
        return max(b - a for a, b in zip(self.success_times, self.success_times[1:]))


def run_rounds(master_pid, tailer):
    """Drive 100 rolling swaps with interleaved reload/pause signals."""
    for round_no in range(1, ROUNDS + 1):
        expected_gen = round_no
        os.kill(master_pid, signal.SIGHUP)
        if round_no % 10 == 0:
            # Mid-swap reload: must be routed to whichever gen owns
            # signals at that instant, and only that gen.
            os.kill(master_pid, signal.SIGUSR1)
        tailer.wait_for(
            lambda e, g=expected_gen: e["ev"] == "swap_done" and e["gen"] == g,
            timeout=5.0,
            desc=f"swap_done gen={expected_gen}",
        )
        os.kill(master_pid, signal.SIGUSR1)
        tailer.wait_for(
            lambda e, g=expected_gen: e["ev"] == "reload_handled" and e["gen"] == g,
            timeout=2.0,
            desc=f"reload_handled gen={expected_gen}",
        )
        if round_no % 4 == 0:
            os.kill(master_pid, signal.SIGTSTP)
            time.sleep(0.03)
            os.kill(master_pid, signal.SIGCONT)
            tailer.wait_for(
                lambda e, g=expected_gen: e["ev"] == "worker_signal"
                and e["sig"] == "CONT" and e["gen"] == g,
                timeout=2.0,
                desc=f"pause/resume gen={expected_gen}",
            )
        if round_no % 10 == 0:
            print(f"  round {round_no}/{ROUNDS} done", flush=True)


def analyze(events):
    """Cross-check the journal for false terminations and missed signals."""
    drained_gens = set()
    spawned = {}
    reaped = {}
    false_terminations = []
    missed = []
    switchovers = []

    def alive_pids(gen_id):
        return [p for p in spawned.get(gen_id, []) if p not in reaped]

    for ev in events:
        if ev["ev"] == "worker_spawn":
            spawned.setdefault(ev["gen"], []).append(ev["pid"])
        elif ev["ev"] == "worker_reaped":
            reaped[ev["pid"]] = ev["rc"]
            if ev["gen"] not in drained_gens and ev["rc"] != 0:
                false_terminations.append(ev)
        elif ev["ev"] == "drain_start":
            drained_gens.add(ev["gen"])
        elif ev["ev"] == "worker_signal" and ev["sig"] == "TERM":
            if ev["gen"] not in drained_gens:
                false_terminations.append(ev)
        elif ev["ev"] == "forward":
            expected = set(alive_pids(ev["gen"]))
            got = {
                e["pid"]
                for e in events
                if e["ev"] == "worker_signal"
                and e["gen"] == ev["gen"]
                and e["sig"] == ev["sig"]
                and e["t"] >= ev["t"]
                and e["t"] <= ev["t"] + 2.0
            }
            missing = expected - got
            if missing:
                missed.append({"forward": ev, "missing_pids": sorted(missing)})
        elif ev["ev"] == "handover" and ev["from_gen"] >= 0:
            switchovers.append(ev["switchover_ms"] / 1000.0)
        elif ev["ev"] == "swap_ignored":
            missed.append(ev)
        elif ev["ev"] == "forward_dropped":
            missed.append(ev)

    return false_terminations, missed, switchovers


def main():
    tmpdir = tempfile.mkdtemp(prefix="genserver-test-")
    journal_path = os.path.join(tmpdir, "journal.jsonl")
    port_file = os.path.join(tmpdir, "port")

    master = subprocess.Popen(
        [
            sys.executable, "-m", "genserver.master",
            "--workers", str(WORKERS_PER_GEN),
            "--journal", journal_path,
            "--port-file", port_file,
        ],
        cwd=REPO_ROOT,
        stdout=open(os.path.join(tmpdir, "master.out"), "w"),
        stderr=subprocess.STDOUT,
    )
    tailer = JournalTailer(journal_path)
    sampler = None
    client = None
    try:
        tailer.wait_for(lambda e: e["ev"] == "master_ready", 10.0, "master_ready")
        with open(port_file) as fh:
            port = int(fh.read().strip())
        tailer.wait_for(
            lambda e: e["ev"] == "handover" and e["to_gen"] == 0,
            10.0, "initial handover",
        )

        sampler = CpuSampler(master.pid)
        client = LoadClient(port)
        sampler.start()
        client.start()
        time.sleep(0.2)  # warm-up so interruption baseline is clean

        started = time.monotonic()
        run_rounds(master.pid, tailer)
        elapsed = time.monotonic() - started

        os.kill(master.pid, signal.SIGTERM)
        rc = master.wait(timeout=15.0)
    finally:
        if client:
            client.stop_flag.set()
        if sampler:
            sampler.stop_flag.set()
        if master.poll() is None:
            master.kill()
            master.wait()

    tailer.poll()
    events = tailer.events
    false_terms, missed, switchovers = analyze(events)

    interruption = client.max_gap()
    max_switch = max(switchovers) if switchovers else float("inf")
    report = {
        "rounds": ROUNDS,
        "elapsed_s": round(elapsed, 2),
        "swaps_completed": sum(1 for e in events if e["ev"] == "swap_done"),
        "false_terminations": len(false_terms),
        "missed_signals": len(missed),
        "max_switchover_s": round(max_switch, 3),
        "cpu_peak_cores": round(sampler.peak, 3),
        "max_interruption_ms": round(interruption * 1000, 1),
        "client_failures": client.failures,
        "client_requests": len(client.success_times),
        "gens_seen_by_clients": len(client.gens_seen),
        "final_serving_gen": client.last_gen,
        "master_exit_rc": rc,
    }
    print(json.dumps(report, indent=2, ensure_ascii=False))

    failures = []
    if false_terms:
        failures.append(f"false terminations: {false_terms[:3]}")
    if missed:
        failures.append(f"missed signals: {missed[:3]}")
    if max_switch > MAX_SWITCHOVER_S:
        failures.append(f"switchover {max_switch:.3f}s > {MAX_SWITCHOVER_S}s")
    if sampler.peak > MAX_CPU_CORES:
        failures.append(f"cpu peak {sampler.peak:.2f} > {MAX_CPU_CORES} cores")
    if interruption > MAX_INTERRUPTION_S:
        failures.append(f"interruption {interruption*1000:.1f}ms > 100ms")
    if client.last_gen != ROUNDS:
        failures.append(f"final serving gen {client.last_gen} != {ROUNDS}")
    if rc != 0:
        failures.append(f"master exit rc={rc}")

    if failures:
        print("FAIL:")
        for failure in failures:
            print(f"  - {failure}")
        print(f"(artifacts kept in {tmpdir})")
        return 1
    print("PASS: all acceptance criteria met over 100 generational swaps.")
    return 0


if __name__ == "__main__":
    sys.exit(main())
