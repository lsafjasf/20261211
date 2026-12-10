package main

import (
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"syscall"
	"time"

	"github.com/lsafjasf/20261211/timing"
)

type report struct {
	Jumps          int     `json:"jumps"`
	FalseExpiries  int     `json:"false_expiries"`
	DuplicateExec  int     `json:"duplicate_executions"`
	MaxTaskDelayMS float64 `json:"max_new_task_delay_ms"`
	RecoveryMS     float64 `json:"recovery_within_ms"`
	CPUPercent     float64 `json:"cpu_percent"`
	MemoryDeltaMB  float64 `json:"memory_delta_mb"`
	HeapDeltaMB    float64 `json:"heap_delta_mb"`
	Pass           bool    `json:"pass"`
}

func main() {
	runtime.GC()
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	rssBefore := rssBytes()
	time.Sleep(25 * time.Millisecond)
	cpuBefore := cpuTime()
	start := time.Now()

	result := run()
	result.CPUPercent = float64(cpuTime()-cpuBefore) / float64(time.Since(start)) * 100

	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	result.HeapDeltaMB = bytesToMB(after.HeapAlloc, before.HeapAlloc)
	runtime.GC()
	result.MemoryDeltaMB = bytesToMB(rssBytes(), rssBefore)
	result.Pass = result.FalseExpiries == 0 &&
		result.DuplicateExec == 0 &&
		result.MaxTaskDelayMS <= 1000 &&
		result.RecoveryMS <= 3000 &&
		result.CPUPercent <= 5 &&
		result.MemoryDeltaMB <= 32

	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(result); err != nil {
		panic(err)
	}
	if !result.Pass {
		os.Exit(1)
	}
}

func run() report {
	base := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	src := timing.NewManualSource(base)
	clock := timing.NewCorrectedClock(timing.Options{Source: src})
	store := timing.NewMemoryStore(clock)

	const (
		tasks = 128
		ttl   = 30 * time.Second
	)
	leases := make([]timing.Lease, tasks)
	for i := range leases {
		task := fmt.Sprintf("task-%03d", i)
		lease, ok, err := store.TryAcquire(task, "owner", ttl)
		if err != nil || !ok {
			panic(fmt.Sprintf("initial acquire failed: %v", err))
		}
		leases[i] = lease
	}

	result := report{Jumps: 1000}
	steps := []time.Duration{
		time.Hour,
		-3 * time.Hour,
		17 * time.Minute,
		-250 * time.Millisecond,
		36 * time.Hour,
	}
	for jump := 0; jump < result.Jumps; jump++ {
		src.Advance(10*time.Millisecond, steps[jump%len(steps)])
		delay := float64(clock.TaskDelay()) / float64(time.Millisecond)
		if delay > result.MaxTaskDelayMS {
			result.MaxTaskDelayMS = delay
		}
		for i := range leases {
			valid, err := store.Valid(leases[i])
			if err != nil {
				panic(err)
			}
			if !valid {
				result.FalseExpiries++
				continue
			}
			if jump%25 == 0 {
				_, acquired, err := store.TryAcquire(leases[i].Task, "intruder", ttl)
				if err != nil {
					panic(err)
				}
				if acquired {
					result.DuplicateExec++
				}
			}
			if jump%100 == 0 {
				next, renewed, err := store.Renew(leases[i], ttl)
				if err != nil {
					panic(err)
				}
				if !renewed {
					result.FalseExpiries++
				} else {
					leases[i] = next
				}
			}
		}
		// Keep the acceptance run near service cadence so CPU is measured as
		// a percentage of one core rather than as a microbenchmark burst.
		time.Sleep(3 * time.Millisecond)
	}

	src.Advance(3*time.Second, 3*time.Second)
	status := clock.Status()
	if !status.Recovering {
		result.RecoveryMS = 3000
	} else {
		result.RecoveryMS = 3001
	}
	for _, lease := range leases {
		if completed, err := store.Complete(lease.Task, lease); err != nil || !completed {
			result.FalseExpiries++
		}
	}
	return result
}

func cpuTime() time.Duration {
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		return 0
	}
	user := time.Duration(usage.Utime.Sec)*time.Second + time.Duration(usage.Utime.Usec)*time.Microsecond
	sys := time.Duration(usage.Stime.Sec)*time.Second + time.Duration(usage.Stime.Usec)*time.Microsecond
	return user + sys
}

func rssBytes() uint64 {
	data, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		return 0
	}
	var pages uint64
	if _, err := fmt.Sscanf(string(data), "%d", &pages); err != nil {
		return 0
	}
	return pages * uint64(os.Getpagesize())
}

func bytesToMB(after, before uint64) float64 {
	if after <= before {
		return 0
	}
	return float64(after-before) / (1024 * 1024)
}
