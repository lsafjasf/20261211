#!/usr/bin/env python3
"""Run the object-storage migration release gate from the repository root."""

from __future__ import annotations

import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent.parent))

from object_migration.gate import main  # noqa: E402


if __name__ == "__main__":
    raise SystemExit(main())
