"""Worker process: serves HTTP on an inherited socket for one generation.

Launched as ``python -m genserver.worker`` by the master.  Configuration
arrives via environment variables:

- ``GENSERVER_GEN``: generation id this worker belongs to
- ``GENSERVER_LISTEN_FD``: inherited, already-bound listening socket
- ``GENSERVER_READY_FD``: pipe; one byte is written once the worker serves
- ``GENSERVER_JOURNAL``: path of the shared event journal
- ``GENSERVER_MASTER_PID``: used for orphan detection

Every signal the worker receives is journaled together with its own
generation id, so the test harness can prove that terminate / pause /
reload only ever landed on the generation the master targeted.
"""

from __future__ import annotations

import os
import signal
import socket
import sys
import time

from genserver.journal import Journal

_stopping = False
_paused = False


def main() -> int:
    global _stopping, _paused

    gen = int(os.environ["GENSERVER_GEN"])
    listen_fd = int(os.environ["GENSERVER_LISTEN_FD"])
    ready_fd = int(os.environ["GENSERVER_READY_FD"])
    journal_path = os.environ["GENSERVER_JOURNAL"]
    master_pid = int(os.environ["GENSERVER_MASTER_PID"])
    worker_index = int(os.environ.get("GENSERVER_WORKER_INDEX", "0"))

    journal = Journal(journal_path, src=f"worker-{worker_index}", gen=gen)

    def on_term(signum, frame):
        global _stopping
        _stopping = True
        journal.event("worker_signal", sig="TERM")

    def on_reload(signum, frame):
        journal.event("worker_signal", sig="USR1")
        journal.event("reload_handled")

    def on_pause(signum, frame):
        global _paused
        _paused = True
        journal.event("worker_signal", sig="TSTP")

    def on_cont(signum, frame):
        global _paused
        _paused = False
        journal.event("worker_signal", sig="CONT")

    signal.signal(signal.SIGTERM, on_term)
    signal.signal(signal.SIGUSR1, on_reload)
    signal.signal(signal.SIGTSTP, on_pause)
    signal.signal(signal.SIGCONT, on_cont)
    signal.signal(signal.SIGINT, signal.SIG_IGN)

    sock = socket.socket(fileno=listen_fd)
    sock.settimeout(0.05)

    os.write(ready_fd, b"R")
    journal.event("worker_ready")

    body = f"gen={gen} worker={worker_index}\n".encode()
    response = (
        b"HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: "
        + str(len(body)).encode()
        + b"\r\nConnection: close\r\n\r\n"
        + body
    )

    while not _stopping:
        if os.getppid() != master_pid:
            journal.event("worker_orphaned")
            break
        if _paused:
            time.sleep(0.005)
            continue
        try:
            conn, _ = sock.accept()
        except socket.timeout:
            continue
        except OSError:
            break
        try:
            conn.settimeout(2.0)
            data = b""
            while b"\r\n\r\n" not in data and len(data) < 65536:
                chunk = conn.recv(4096)
                if not chunk:
                    break
                data += chunk
            conn.sendall(response)
        except OSError:
            pass
        finally:
            conn.close()

    journal.event("worker_exit")
    journal.close()
    os.close(ready_fd)
    sock.close()
    return 0


if __name__ == "__main__":
    sys.exit(main())
