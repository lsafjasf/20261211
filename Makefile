.PHONY: test race bench check

test:
	go test ./... -count=1

race:
	go test -race ./... -count=1

bench:
	go run ./cmd/walbench -out artifacts/benchmark.json

check: test race bench
