.PHONY: test race bench verify

TMPDIR ?= $(CURDIR)/.tmp
export TMPDIR

prepare:
	mkdir -p $(TMPDIR)

test: prepare
	go test ./... -count=1

race: prepare
	go test -race ./... -count=1

bench: prepare
	go run ./cmd/memtable-bench \
		-records 1200000 -writers 16 -rotations 1000 \
		-out artifacts/benchmark.json

verify: test bench
