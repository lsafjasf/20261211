#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

mkdir -p .gotmp artifacts
export TMPDIR="$ROOT/.gotmp"

echo "== gofmt =="
unformatted="$(gofmt -l wal cmd)"
if [[ -n "$unformatted" ]]; then
  echo "unformatted files:"
  echo "$unformatted"
  exit 1
fi

echo "== go vet =="
go vet ./...

echo "== go test =="
go test ./... -count=1

echo "== race test =="
go test ./wal -race -count=1

echo "== build walbench =="
go build -o .gotmp/walbench ./cmd/walbench

echo "== mixed-write scheduling SLO benchmark (fsync disabled to isolate scheduler) =="
DURATION="${DURATION:-3s}"
.gotmp/walbench \
  -duration "$DURATION" \
  -sync=false \
  -report artifacts/wal-slo-report.json \
  "$@"

echo "== durable fsync smoke (fair mode) =="
SYNC_DURATION="${SYNC_DURATION:-1s}"
.gotmp/walbench \
  -modes fair \
  -duration "$SYNC_DURATION" \
  -sync=true \
  -report artifacts/wal-sync-smoke.json

echo "ACCEPTANCE PASS"
