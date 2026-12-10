.PHONY: test vet bench verify

test:
	go test ./...

vet:
	go vet ./...

bench:
	go test -run '^$$' -bench . -benchmem

verify: test vet
	go run ./cmd/kvid bench
