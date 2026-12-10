"""Command line interface for dependency graph validation."""

from __future__ import annotations

import argparse
import json
import sys
from pathlib import Path
from typing import Sequence

from .errors import DepGraphError, error_payload
from .loader import loads


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        prog="python -m depgraph.cli",
        description="Load a serialized dependency graph and report cycles, missing nodes, and edge caps.",
    )
    parser.add_argument(
        "command",
        nargs="?",
        choices=("validate",),
        default="validate",
        help="command to run (default: validate)",
    )
    parser.add_argument("path", help="UTF-8 JSON graph document")
    parser.add_argument(
        "--edge-limit",
        type=int,
        default=None,
        help="override the document edge limit; counts edges strictly greater than this value",
    )
    parser.add_argument(
        "--compact",
        action="store_true",
        help="emit compact JSON instead of indented JSON",
    )
    return parser


def run_cli(argv: Sequence[str] | None = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    if args.edge_limit is not None and args.edge_limit < 0:
        parser.error("--edge-limit must be non-negative")

    path = Path(args.path)
    try:
        text = path.read_text(encoding="utf-8")
        report = loads(text, edge_limit=args.edge_limit)
    except OSError as exc:
        payload = {"code": "FILE_READ_ERROR", "message": str(exc), "path": str(path)}
        print(json.dumps(payload, ensure_ascii=False, indent=2), file=sys.stderr)
        return 1
    except DepGraphError as exc:
        payload = error_payload(exc)
        payload["path"] = str(path)
        print(json.dumps(payload, ensure_ascii=False, indent=2), file=sys.stderr)
        return 1

    payload = report.to_dict()
    if args.compact:
        print(json.dumps(payload, ensure_ascii=False, separators=(",", ":")))
    else:
        print(json.dumps(payload, ensure_ascii=False, indent=2))
    return 0 if report.ok else 2


def main() -> None:
    raise SystemExit(run_cli())


if __name__ == "__main__":
    main()
