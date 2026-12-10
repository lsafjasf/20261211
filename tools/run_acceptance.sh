#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
mkdir -p .tmp artifacts
TMPDIR="$PWD/.tmp" python3 -m unittest discover -s tests -v
TMPDIR="$PWD/.tmp" python3 benchmark.py --keys 120000 --conflicts-per-kind 256 --samples 5000 \
  --report artifacts/lsm-convergence-report.json 2>&1 | tee artifacts/lsm-convergence-console.txt
TMPDIR="$PWD/.tmp" python3 benchmark.py --keys 200000 --conflicts-per-kind 500 --samples 8000 --report artifacts/lsm-convergence-stress-200k.json
TMPDIR="$PWD/.tmp" python3 demo.py
