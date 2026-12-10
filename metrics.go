package orphan

import (
	"bufio"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// IOMetrics is a bounded logical accounting of metadata and index reads.
// It complements, rather than replaces, operating-system counters.
type IOMetrics struct {
	StatCalls          int64 `json:"stat_calls"`
	DirectoryEntries   int64 `json:"directory_entries"`
	DirectoryNameBytes int64 `json:"directory_name_bytes"`
	MetadataReadBytes  int64 `json:"metadata_read_bytes"`
	ManifestReadBytes  int64 `json:"manifest_read_bytes"`
	JournalReadBytes   int64 `json:"journal_read_bytes"`
	PlanWriteBytes     int64 `json:"plan_write_bytes"`
}

// IOCollector is safe for concurrent scanner workers.
type IOCollector struct {
	statCalls          atomic.Int64
	directoryEntries   atomic.Int64
	directoryNameBytes atomic.Int64
	metadataReadBytes  atomic.Int64
	manifestReadBytes  atomic.Int64
	journalReadBytes   atomic.Int64
	planWriteBytes     atomic.Int64
}

func (m *IOCollector) addStat() { m.statCalls.Add(1) }
func (m *IOCollector) addDirectoryEntry(name string) {
	m.directoryEntries.Add(1)
	m.directoryNameBytes.Add(int64(len(name)))
}
func (m *IOCollector) addMetadataRead(n int) {
	m.metadataReadBytes.Add(int64(n))
}
func (m *IOCollector) addManifestRead(n int) {
	m.metadataReadBytes.Add(int64(n))
	m.manifestReadBytes.Add(int64(n))
}
func (m *IOCollector) addJournalRead(n int) {
	m.metadataReadBytes.Add(int64(n))
	m.journalReadBytes.Add(int64(n))
}
func (m *IOCollector) addPlanWrite(n int) { m.planWriteBytes.Add(int64(n)) }

// Snapshot returns a consistent-enough value for a report. Individual counters
// are atomic; report aggregation does not need a global scan lock.
func (m *IOCollector) Snapshot() IOMetrics {
	return IOMetrics{
		StatCalls:          m.statCalls.Load(),
		DirectoryEntries:   m.directoryEntries.Load(),
		DirectoryNameBytes: m.directoryNameBytes.Load(),
		MetadataReadBytes:  m.metadataReadBytes.Load(),
		ManifestReadBytes:  m.manifestReadBytes.Load(),
		JournalReadBytes:   m.journalReadBytes.Load(),
		PlanWriteBytes:     m.planWriteBytes.Load(),
	}
}

// CurrentRSSBytes reads the Linux VmRSS field. It returns zero on platforms
// or containers where the field is unavailable.
func CurrentRSSBytes() int64 {
	data, err := os.ReadFile("/proc/self/status")
	if err != nil {
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		return int64(ms.Sys)
	}
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "VmRSS:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return 0
		}
		value, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			return 0
		}
		return value * 1024
	}
	return 0
}

// RSSSampler records the largest VmRSS observed while a check is running.
type RSSSampler struct {
	peak atomic.Int64
	stop chan struct{}
	done chan struct{}
}

// StartRSSSampler samples every interval. A zero interval defaults to 25 ms.
func StartRSSSampler(interval time.Duration) *RSSSampler {
	if interval <= 0 {
		interval = 25 * time.Millisecond
	}
	s := &RSSSampler{stop: make(chan struct{}), done: make(chan struct{})}
	s.peak.Store(CurrentRSSBytes())
	go func() {
		defer close(s.done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-s.stop:
				if rss := CurrentRSSBytes(); rss > s.peak.Load() {
					s.peak.Store(rss)
				}
				return
			case <-ticker.C:
				if rss := CurrentRSSBytes(); rss > s.peak.Load() {
					s.peak.Store(rss)
				}
			}
		}
	}()
	return s
}

// PeakBytes returns the maximum sampled RSS.
func (s *RSSSampler) PeakBytes() int64 { return s.peak.Load() }

// Stop stops sampling and returns the final peak.
func (s *RSSSampler) Stop() int64 {
	close(s.stop)
	<-s.done
	return s.peak.Load()
}
