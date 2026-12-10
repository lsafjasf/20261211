package timerreconfig

import (
	"context"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var acceptanceCounts []atomic.Uint32

func recordAcceptanceEvent(event Event) {
	acceptanceCounts[event.Handle].Add(1)
}

func TestMillionTimerAcceptance(t *testing.T) {
	if os.Getenv("TIMERBENCH_ACCEPTANCE") != "1" {
		t.Skip("set TIMERBENCH_ACCEPTANCE=1 to run the million-timer acceptance test")
	}

	const (
		timerCount  = 1_000_000
		cancelCount = 10_000
	)

	options := DefaultOptions()
	options.WorkerCount = 64
	options.Capacity = timerCount
	options.Initial = Parameters{
		Resolution:  time.Millisecond,
		WorkerCount: 64,
		CatchUp:     CatchUpAlign,
	}
	options.ReconfigTimeout = 8 * time.Second

	rssBefore := readRSSMiB()
	var rssMu sync.Mutex
	peakRSS := rssBefore
	stopSampling := make(chan struct{})
	samplingDone := make(chan struct{})
	go func() {
		defer close(samplingDone)
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopSampling:
				return
			case <-ticker.C:
				current := readRSSMiB()
				rssMu.Lock()
				peakRSS = max(peakRSS, current)
				rssMu.Unlock()
			}
		}
	}()
	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)
	scheduler, err := New(options)
	if err != nil {
		t.Fatal(err)
	}
	defer scheduler.Close()

	base := time.Now().Add(2 * time.Second)
	handles := make([]Handle, timerCount)
	acceptanceCounts = make([]atomic.Uint32, timerCount)
	defer func() { acceptanceCounts = nil }()
	canceled := make([]atomic.Bool, cancelCount)

	setupStart := time.Now()
	for i := range timerCount {
		handle, scheduleErr := scheduler.Schedule(
			ScheduleSpec{At: base.Add(time.Duration(i%2000) * time.Millisecond)},
			recordAcceptanceEvent,
		)
		if scheduleErr != nil {
			t.Fatal(scheduleErr)
		}
		handles[i] = handle
	}
	setupDuration := time.Since(setupStart)
	rssAfterSetup := readRSSMiB()
	var memSetup runtime.MemStats
	runtime.ReadMemStats(&memSetup)

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	report, err := scheduler.Reconfigure(ctx, Parameters{
		Resolution:  2 * time.Millisecond,
		WorkerCount: 48,
		CatchUp:     CatchUpAlign,
	})
	if err != nil {
		t.Fatal(err)
	}
	if report.Duration > 8*time.Second {
		t.Fatalf("reconfiguration took %s", report.Duration)
	}

	canceledTimers := 0
	for i := range cancelCount {
		canceled[i].Store(true)
		if scheduler.Cancel(handles[i]) {
			canceledTimers++
		}
	}

	expected := timerCount - canceledTimers
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if int(scheduler.Stats().Completed) == expected {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	missing := 0
	duplicates := 0
	for i := range timerCount {
		got := acceptanceCounts[i].Load()
		if i < cancelCount && canceled[i].Load() {
			if got != 0 {
				t.Fatalf("canceled timer %d fired %d times", i, got)
			}
			continue
		}
		if got == 0 {
			missing++
		}
		if got > 1 {
			duplicates++
		}
	}

	stats := scheduler.Stats()
	rssAfterRun := readRSSMiB()
	var memAfter runtime.MemStats
	runtime.ReadMemStats(&memAfter)
	rssMu.Lock()
	peakRSS = max(peakRSS, rssAfterSetup, rssAfterRun)
	observedPeak := peakRSS
	rssMu.Unlock()
	close(stopSampling)
	<-samplingDone
	t.Logf(
		"setup=%s reconfig=%s migrated=%d fired=%d missing=%d duplicates=%d wakeMax=%s startMax=%s rssDelta=%.1fMiB heapSetup=%.1fMiB heapEnd=%.1fMiB",
		setupDuration, report.Duration, report.MigratedTimers, stats.Fired,
		missing, duplicates, stats.WakeMax, stats.StartMax, observedPeak-rssBefore,
		float64(memSetup.HeapAlloc-memBefore.HeapAlloc)/(1<<20),
		float64(memAfter.HeapAlloc-memBefore.HeapAlloc)/(1<<20),
	)
	if missing != 0 || duplicates != 0 {
		t.Fatalf("missing=%d duplicates=%d", missing, duplicates)
	}
	if stats.WakeMax > 20*time.Millisecond || stats.StartMax > 20*time.Millisecond {
		t.Fatalf("wake=%s start=%s", stats.WakeMax, stats.StartMax)
	}
	if observedPeak-rssBefore > 96 {
		t.Fatalf("RSS delta %.1f MiB exceeded 96 MiB", observedPeak-rssBefore)
	}
}

func readRSSMiB() float64 {
	data, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "VmRSS:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return 0
		}
		kib, parseErr := strconv.ParseFloat(fields[1], 64)
		if parseErr != nil {
			return 0
		}
		return kib / 1024
	}
	return 0
}
