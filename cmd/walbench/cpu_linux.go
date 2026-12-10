package main

import (
	"math"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

const clockTicksPerSecond = 100

func rusageCPUSeconds() float64 {
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		return 0
	}
	user := time.Duration(usage.Utime.Sec)*time.Second + time.Duration(usage.Utime.Usec)*time.Microsecond
	system := time.Duration(usage.Stime.Sec)*time.Second + time.Duration(usage.Stime.Usec)*time.Microsecond
	return (user + system).Seconds()
}

type cpuSampler struct {
	stop     chan struct{}
	done     chan struct{}
	maxCores atomic.Uint64
}

func startCPUSampler() *cpuSampler {
	sampler := &cpuSampler{
		stop: make(chan struct{}),
		done: make(chan struct{}),
	}
	go sampler.loop()
	return sampler
}

func (s *cpuSampler) stopAndMax() float64 {
	close(s.stop)
	<-s.done
	peak := math.Float64frombits(s.maxCores.Load())
	return math.Round(peak*1000) / 1000
}

func (s *cpuSampler) loop() {
	defer close(s.done)
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()

	lastTicks, hasLast := readProcessCPUTicks()
	lastTime := time.Now()

	for {
		select {
		case <-s.stop:
			return
		case now := <-ticker.C:
			ticks, ok := readProcessCPUTicks()
			if !ok || !hasLast {
				lastTicks, hasLast = ticks, ok
				lastTime = now
				continue
			}
			elapsed := now.Sub(lastTime).Seconds()
			if elapsed > 0 {
				cores := float64(ticks-lastTicks) / float64(clockTicksPerSecond) / elapsed
				for {
					current := math.Float64frombits(s.maxCores.Load())
					if cores <= current || s.maxCores.CompareAndSwap(math.Float64bits(current), math.Float64bits(cores)) {
						break
					}
				}
			}
			lastTicks = ticks
			lastTime = now
		}
	}
}

func readProcessCPUTicks() (uint64, bool) {
	data, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		return 0, false
	}
	text := string(data)
	right := strings.LastIndexByte(text, ')')
	if right < 0 {
		return 0, false
	}
	fields := strings.Fields(text[right+1:])
	if len(fields) < 13 {
		return 0, false
	}
	userTicks, err := strconv.ParseUint(fields[11], 10, 64)
	if err != nil {
		return 0, false
	}
	systemTicks, err := strconv.ParseUint(fields[12], 10, 64)
	if err != nil {
		return 0, false
	}
	return userTicks + systemTicks, true
}
