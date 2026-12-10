# Cross-process timing with online clock correction

This repository provides a Go implementation of drift-corrected timing for
leases, exponential backoff, and timeouts. Deadlines are derived from a
continuous logical timeline backed by the host monotonic clock. Wall-clock
steps are observed, but they never move an active deadline.

## Design

- `timing.CorrectedClock` estimates drift from reference samples. Large
  reference offsets are rejected instead of stepped into live deadlines.
- Wall-clock steps increment a jump counter and briefly hold new task starts
  for 500 ms. The hold is capped at one second.
- `timing.MemoryStore` is the in-process lease model. `timing.FileStore` is
  the cross-process lease authority, using `flock`, atomic file replacement,
  and a persisted monotonic anchor.
- Every ownership change receives a new fencing token. Expired or preempted
  owners cannot renew, complete, or overwrite a task.
- `Backoff`, `Sleep`, `After`, and `WithTimeout` all use corrected time, so a
  wall-clock jump cannot shorten a retry or timeout.

## Usage

```go
clock := timing.NewCorrectedClock(timing.Options{})
store, _ := timing.OpenFileStore("/var/lib/myapp/leases.json")

ctx, cancel := clock.WithTimeout(context.Background(), 2*time.Second)
defer cancel()

lease, ok, err := store.TryAcquire("job-42", "worker-a", 10*time.Second)
if err == nil && ok {
	// Pass lease.Token to the downstream write as a fencing token.
	_, _ = store.Complete("job-42", lease)
}
```

Reference samples can be fed to `CorrectedClock.Observe` or
`FileStore.ObserveReference`. The first sample calibrates the logical epoch;
subsequent samples update the bounded drift rate.

## Verification

```sh
go test ./...
go test -race ./timing
go run ./cmd/timing-bench
```

The acceptance run injects 1000 wall-clock jumps into 128 active leases and
checks false expiries, duplicate acquisition, recovery delay, new-task delay,
CPU, and RSS growth. The current thresholds are:

- false expiries: `0`
- duplicate executions: `0`
- new-task delay: at most `1000 ms`
- recovery: at most `3000 ms`
- CPU: at most `5%` of one core
- RSS growth: at most `32 MB`

CPU is measured over a service-cadence run rather than as a compile or startup
microbenchmark.
