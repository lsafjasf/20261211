package main

import (
	"bufio"
	"fmt"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

func medianDuration(runs int, fn func() error) (time.Duration, error) {
	if runs < 3 {
		runs = 3
	}
	samples := make([]time.Duration, 0, runs)
	for i := 0; i < runs; i++ {
		runtime.GC()
		start := time.Now()
		if err := fn(); err != nil {
			return 0, err
		}
		samples = append(samples, time.Since(start))
	}
	sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
	return samples[len(samples)/2], nil
}

func peakRSSBytes() (uint64, string) {
	f, err := os.Open("/proc/self/status")
	if err != nil {
		return 0, "unavailable"
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "VmHWM:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			break
		}
		kib, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			break
		}
		return kib * 1024, "VmHWM"
	}
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return stats.Sys, "runtime.Sys"
}

func throughputRatio(newTime, baselineTime time.Duration) float64 {
	if newTime <= 0 {
		return 0
	}
	return float64(baselineTime) / float64(newTime)
}

func rate(part, total int) float64 {
	if total == 0 {
		return 1
	}
	return float64(part) / float64(total)
}

func formattedDuration(d time.Duration) string {
	return fmt.Sprintf("%.4fs", d.Seconds())
}
