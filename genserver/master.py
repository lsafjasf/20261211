"""Master process: owns the listen socket and routes signals by generation.

Signal ownership model
----------------------
At any instant exactly one generation *owns* externally-originated
signals.  The master keeps an authoritative routing table
``{gen_id: [worker pids]}`` plus a single ``owner_gen`` pointer.

- SIGHUP            -> rolling swap: spawn gen N+1, wait until ready,
                       atomically move ``owner_gen`` to N+1 (handover),
                       then gracefully drain gen N.
- SIGUSR1 (reload)  -> forwarded only to the owning generation's pids.
- SIGTSTP/SIGCONT   -> pause/resume only the owning generation.
- SIGTERM/SIGINT    -> graceful shutdown: drain the owning generation.

Because signals are delivered to explicit pids of the owning generation
only, a terminate / pause / reload can never hit a worker of another
generation, and the handover is a single pointer swap in the master's
main loop, so no signal is ever routed to a half-retired generation.
"""

from __future__ import annotations

import argparse
import collections
import os
import select
import signal
import socket
import subprocess
import sys
import time

from genserver.journal import Journal

READY_TIMEOUT = 5.0
DRAIN_TIMEOUT = 5.0


class Generation:
    def __init__(self, gen_id: int):
        self.id = gen_id
        self.procs: list[subprocess.Popen] = []
        self.ready_r = -1
        self.ready_count = 0
        self.spawned_at = 0.0
        self.drain_deadline = 0.0
        self.state = "SPAWNING"  # SPAWNING -> ACTIVE -> DRAINING -> STOPPED


class Master:
    def __init__(self, args):
        self.args = args
        self.journal = Journal(args.journal, src="master")
        self.listen_sock = self._bind()
        self.gens: dict[int, Generation] = {}
        self.owner_gen = -1
        self.next_gen = 0
        self.pending = collections.deque()
        self.swap_phase = None  # None -> WAIT_READY -> DRAINING -> None
        self.swap_started = 0.0
        self.shutting_down = False

    def _bind(self) -> socket.socket:
        sock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        sock.bind((self.args.host, self.args.port))
        sock.listen(256)
        sock.set_inheritable(True)
        return sock

    # ---------------------------------------------------------- generations
    def spawn_generation(self) -> Generation:
        gen = Generation(self.next_gen)
        self.next_gen += 1
        ready_r, ready_w = os.pipe()
        os.set_inheritable(ready_w, True)
        gen.ready_r = ready_r
        listen_fd = self.listen_sock.fileno()
        for index in range(self.args.workers):
            env = dict(
                os.environ,
                GENSERVER_GEN=str(gen.id),
                GENSERVER_LISTEN_FD=str(listen_fd),
                GENSERVER_READY_FD=str(ready_w),
                GENSERVER_JOURNAL=self.args.journal,
                GENSERVER_MASTER_PID=str(os.getpid()),
                GENSERVER_WORKER_INDEX=str(index),
            )
            proc = subprocess.Popen(
                [sys.executable, "-m", "genserver.worker"],
                env=env,
                pass_fds=(listen_fd, ready_w),
                cwd=os.path.dirname(os.path.dirname(os.path.abspath(__file__))),
            )
            gen.procs.append(proc)
            self.journal.event("worker_spawn", gen=gen.id, pid=proc.pid)
        os.close(ready_w)
        gen.spawned_at = time.monotonic()
        self.gens[gen.id] = gen
        return gen

    def forward(self, sig_name: str, sig: int) -> None:
        """Route a signal to the owning generation's workers only."""
        gen = self.gens.get(self.owner_gen)
        if gen is None or gen.state != "ACTIVE":
            self.journal.event("forward_dropped", sig=sig_name, owner=self.owner_gen)
            return
        self.journal.event("forward", sig=sig_name, gen=gen.id)
        for proc in gen.procs:
            if proc.poll() is None:
                try:
                    os.kill(proc.pid, sig)
                except ProcessLookupError:
                    pass

    def drain(self, gen: Generation) -> None:
        if gen.state in ("DRAINING", "STOPPED"):
            return
        gen.state = "DRAINING"
        gen.drain_deadline = time.monotonic() + DRAIN_TIMEOUT
        self.journal.event("drain_start", gen=gen.id)
        for proc in gen.procs:
            if proc.poll() is None:
                try:
                    os.kill(proc.pid, signal.SIGTERM)
                except ProcessLookupError:
                    pass

    # ------------------------------------------------------------- swapping
    def start_swap(self) -> None:
        if self.swap_phase is not None or self.shutting_down:
            self.journal.event("swap_ignored", reason="busy")
            return
        self.swap_phase = "WAIT_READY"
        self.swap_started = time.monotonic()
        self.journal.event("swap_start", from_gen=self.owner_gen)
        self.spawn_generation()

    def maybe_handover(self) -> None:
        if self.swap_phase != "WAIT_READY":
            return
        new = self.gens[self.next_gen - 1]
        if new.state != "ACTIVE":
            if time.monotonic() - new.spawned_at > READY_TIMEOUT:
                self.journal.event("swap_abort", gen=new.id, reason="ready_timeout")
                self.drain(new)
                self.swap_phase = None
            return
        old = self.gens.get(self.owner_gen)
        self.owner_gen = new.id
        self.swap_phase = "DRAINING"
        handover_at = time.monotonic()
        self.journal.event(
            "handover",
            from_gen=old.id if old else -1,
            to_gen=new.id,
            switchover_ms=round((handover_at - self.swap_started) * 1000, 3),
        )
        if old is not None:
            self.drain(old)

    def reap(self) -> None:
        for gen in list(self.gens.values()):
            if gen.state != "DRAINING":
                continue
            alive = [p for p in gen.procs if p.poll() is None]
            if alive and time.monotonic() > gen.drain_deadline:
                for proc in alive:
                    try:
                        os.kill(proc.pid, signal.SIGKILL)
                    except ProcessLookupError:
                        pass
                    self.journal.event("drain_kill", gen=gen.id, pid=proc.pid)
                alive = []
            for proc in gen.procs:
                rc = proc.poll()
                if rc is not None and not getattr(proc, "_journaled", False):
                    proc._journaled = True
                    self.journal.event("worker_reaped", gen=gen.id, pid=proc.pid, rc=rc)
            if not alive:
                gen.state = "STOPPED"
                os.close(gen.ready_r)
                self.journal.event("gen_stopped", gen=gen.id)
                if self.swap_phase == "DRAINING" and gen.id != self.owner_gen:
                    self.swap_phase = None
                    self.journal.event(
                        "swap_done",
                        gen=self.owner_gen,
                        duration_ms=round((time.monotonic() - self.swap_started) * 1000, 3),
                    )

    # ------------------------------------------------------------ main loop
    def on_signal(self, signum, frame) -> None:
        self.pending.append(signum)
        self.journal.event("master_signal", sig=signal.Signals(signum).name)

    def process_signals(self) -> None:
        while self.pending:
            signum = self.pending.popleft()
            if signum == signal.SIGHUP:
                self.start_swap()
            elif signum == signal.SIGUSR1:
                self.forward("USR1", signal.SIGUSR1)
            elif signum == signal.SIGTSTP:
                self.forward("TSTP", signal.SIGTSTP)
            elif signum == signal.SIGCONT:
                self.forward("CONT", signal.SIGCONT)
            elif signum in (signal.SIGTERM, signal.SIGINT):
                self.shutting_down = True

    def shutdown(self) -> None:
        self.journal.event("shutdown_start")
        for gen in list(self.gens.values()):
            self.drain(gen)
        deadline = time.monotonic() + DRAIN_TIMEOUT
        while time.monotonic() < deadline:
            self.reap()
            if all(g.state == "STOPPED" for g in self.gens.values()):
                break
            time.sleep(0.005)
        self.journal.event("master_exit")
        self.journal.close()

    def run(self) -> int:
        for sig in (signal.SIGHUP, signal.SIGUSR1, signal.SIGTSTP,
                    signal.SIGCONT, signal.SIGTERM, signal.SIGINT):
            signal.signal(sig, self.on_signal)

        first = self.spawn_generation()
        port = self.listen_sock.getsockname()[1]
        with open(self.args.port_file, "w") as fh:
            fh.write(str(port))
        self.journal.event("master_ready", port=port)

        while not self.shutting_down:
            self.process_signals()
            for gen in self.gens.values():
                if gen.state == "SPAWNING":
                    r, _, _ = select.select([gen.ready_r], [], [], 0)
                    if r:
                        data = os.read(gen.ready_r, 64)
                        gen.ready_count += data.count(b"R")
                        if gen.ready_count >= self.args.workers:
                            gen.state = "ACTIVE"
                            self.journal.event("gen_active", gen=gen.id)
                            if gen.id == first.id and self.owner_gen == -1:
                                self.owner_gen = gen.id
                                self.journal.event("handover", from_gen=-1,
                                                   to_gen=gen.id, switchover_ms=0.0)
            self.maybe_handover()
            self.reap()
            time.sleep(0.002)

        self.shutdown()
        return 0


def main() -> int:
    parser = argparse.ArgumentParser(description="generational master")
    parser.add_argument("--host", default="127.0.0.1")
    parser.add_argument("--port", type=int, default=0)
    parser.add_argument("--workers", type=int, default=2)
    parser.add_argument("--journal", required=True)
    parser.add_argument("--port-file", required=True)
    args = parser.parse_args()
    return Master(args).run()


if __name__ == "__main__":
    sys.exit(main())
