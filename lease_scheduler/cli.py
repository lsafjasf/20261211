from __future__ import annotations

import argparse
import json
import logging
import signal
import sys
import threading
from dataclasses import asdict
from pathlib import Path

from .benchmark import run_benchmark, write_report
from .engine import LeaseScheduler
from .ledger import LeaseLedger
from .models import TaskSpec
from .resources import cpu_affinity_limit


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        prog="lease-scheduler",
        description="Windowed, idempotent lease scheduler for offline migration",
    )
    parser.add_argument("--version", action="version", version="%(prog)s 0.1.0")
    subparsers = parser.add_subparsers(dest="command", required=True)

    init = subparsers.add_parser("init", help="create the lease ledger")
    init.add_argument("--db", required=True, type=Path)

    submit = subparsers.add_parser("submit", help="submit tasks from a JSON file")
    submit.add_argument("--db", required=True, type=Path)
    submit.add_argument("--input", required=True, type=Path)

    run = subparsers.add_parser("run", help="run a scheduler cluster")
    run.add_argument("--db", required=True, type=Path)
    run.add_argument("--cluster", required=True)
    run.add_argument("--batch-size", type=int, default=512)
    run.add_argument("--poll-seconds", type=float, default=0.1)
    run.add_argument("--dispatchers", type=int, default=1)
    run.add_argument("--max-cpus", type=int, default=2)

    stats = subparsers.add_parser("stats", help="print ledger statistics")
    stats.add_argument("--db", required=True, type=Path)

    benchmark = subparsers.add_parser("benchmark", help="run the migration benchmark")
    benchmark.add_argument("--tasks", type=int, default=10_000)
    benchmark.add_argument("--clusters", type=int, default=2)
    benchmark.add_argument("--batch-size", type=int, default=512)
    benchmark.add_argument("--window-seconds", type=float, default=600.0)
    benchmark.add_argument("--max-cpus", type=int, default=2)
    benchmark.add_argument("--output", type=Path, default=Path("artifacts/benchmark.json"))
    return parser


def _read_specs(path: Path) -> list[TaskSpec]:
    payload = json.loads(path.read_text(encoding="utf-8"))
    if isinstance(payload, dict):
        payload = payload.get("tasks")
    if not isinstance(payload, list):
        raise ValueError("input must be a JSON array or an object with a 'tasks' array")
    specs: list[TaskSpec] = []
    for item in payload:
        specs.append(
            TaskSpec(
                task_id=str(item["task_id"]),
                window_start=float(item["window_start"]),
                window_end=float(item["window_end"]),
                idempotency_key=item.get("idempotency_key"),
                payload=str(item.get("payload", "")),
            )
        )
    return specs


def _run_cluster(args: argparse.Namespace) -> int:
    logging.basicConfig(
        level=logging.INFO,
        format="%(asctime)s %(levelname)s %(name)s %(message)s",
    )
    stop = threading.Event()

    def request_stop(signum: int, _frame: object) -> None:
        logging.info("received signal %s; draining scheduler", signum)
        stop.set()

    signal.signal(signal.SIGINT, request_stop)
    signal.signal(signal.SIGTERM, request_stop)
    with cpu_affinity_limit(args.max_cpus):
        scheduler = LeaseScheduler(
            args.db,
            cluster_id=args.cluster,
            batch_size=args.batch_size,
            poll_interval_seconds=args.poll_seconds,
        )
        scheduler.run(stop_event=stop, dispatchers=args.dispatchers)
    return 0


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    if args.command == "init":
        LeaseLedger(args.db)
        print(args.db)
        return 0
    if args.command == "submit":
        specs = _read_specs(args.input)
        accepted = LeaseLedger(args.db).submit_many(specs)
        print(json.dumps({"submitted": len(specs), "accepted": accepted}))
        return 0
    if args.command == "run":
        return _run_cluster(args)
    if args.command == "stats":
        print(json.dumps(asdict(LeaseLedger(args.db).stats()), indent=2))
        return 0
    if args.command == "benchmark":
        report = run_benchmark(
            task_count=args.tasks,
            cluster_count=args.clusters,
            batch_size=args.batch_size,
            timeout_seconds=args.window_seconds,
            max_cpus=args.max_cpus,
        )
        write_report(report, args.output)
        print(json.dumps(report, ensure_ascii=False, indent=2))
        return 0 if report["summary"]["overall_pass"] else 1
    raise AssertionError(f"unhandled command: {args.command}")


if __name__ == "__main__":
    sys.exit(main())
