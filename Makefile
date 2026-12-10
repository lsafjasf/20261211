.PHONY: test perf budget fuzz vet

test:
	go test ./...

vet:
	go vet ./...

perf:
	go run ./cmd/perfcheck

budget:
	SLS_PERF=1 go test -run TestThroughputBudget -v .

fuzz:
	go test -run '^$$' -fuzz FuzzChunkInvariance -fuzztime=10s .
