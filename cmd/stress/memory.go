package main

import "syscall"

// MemoryResult captures peak resident set size via getrusage.
type MemoryResult struct {
	PeakRSSBytes int64   `json:"peak_rss_bytes"`
	PeakRSSMiB   float64 `json:"peak_rss_mib"`
	LimitMiB     int     `json:"limit_mib"`
	WithinLimit  bool    `json:"within_limit"`
	Source       string  `json:"source"`
}

func measureMemory() MemoryResult {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		panic(err)
	}
	// On Linux ru_maxrss is reported in kilobytes.
	bytes := ru.Maxrss * 1024
	const limitMiB = 64
	return MemoryResult{
		PeakRSSBytes: bytes,
		PeakRSSMiB:   float64(bytes) / (1 << 20),
		LimitMiB:     limitMiB,
		WithinLimit:  bytes < limitMiB<<20,
		Source:       "getrusage(RUSAGE_SELF).ru_maxrss",
	}
}
