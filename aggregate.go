package orphan

import (
	"sort"
	"sync"
)

type scanAggregate struct {
	mu             sync.Mutex
	entries        int64
	files          int64
	directories    int64
	gone           int64
	filesByClass   map[Class]int64
	bytesByClass   map[Class]int64
	eligibleFiles  int64
	eligibleBytes  int64
	protectedFiles int64
	protectedBytes int64
	samples        map[Class][]string
	sampleLimit    int
	warnings       []string
	firstError     error
}

func newScanAggregate(sampleLimit int) *scanAggregate {
	return &scanAggregate{
		filesByClass: make(map[Class]int64),
		bytesByClass: make(map[Class]int64),
		samples:      make(map[Class][]string),
		sampleLimit:  sampleLimit,
	}
}

func (a *scanAggregate) observeDirectory() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.entries++
	a.directories++
}

func (a *scanAggregate) observeFile(classification Classification) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.entries++
	a.files++
	a.filesByClass[classification.Class]++
	a.bytesByClass[classification.Class] += classification.SizeBytes

	switch classification.Class {
	case ClassFailedUpload, ClassHistoryExpired:
		if classification.Eligible {
			a.eligibleFiles++
			a.eligibleBytes += classification.SizeBytes
		} else {
			a.protectedFiles++
			a.protectedBytes += classification.SizeBytes
		}
	case ClassActive, ClassHistoryRetained, ClassUploadInProgress:
		a.protectedFiles++
		a.protectedBytes += classification.SizeBytes
	}

	if a.sampleLimit > 0 {
		sample := a.samples[classification.Class]
		if len(sample) < a.sampleLimit {
			a.samples[classification.Class] = append(sample, classification.Path)
		}
	}
}

func (a *scanAggregate) observeGone() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.gone++
}

func (a *scanAggregate) addWarning(message string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.warnings = append(a.warnings, message)
}

func (a *scanAggregate) setError(err error) {
	if err == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.firstError == nil {
		a.firstError = err
	}
}

func (a *scanAggregate) error() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.firstError
}

func (a *scanAggregate) buildReport(cfg Config, report *ScanReport, io *IOCollector) *ScanReport {
	a.mu.Lock()
	defer a.mu.Unlock()

	report.EntriesScanned = a.entries
	report.FilesScanned = a.files
	report.DirectoriesScanned = a.directories
	report.GoneDuringScan = a.gone
	report.FilesByClass = make(map[Class]int64, len(a.filesByClass))
	report.BytesByClass = make(map[Class]int64, len(a.bytesByClass))
	for class, count := range a.filesByClass {
		report.FilesByClass[class] = count
		report.BytesByClass[class] = a.bytesByClass[class]
	}
	report.EligibleFiles = a.eligibleFiles
	report.EligibleBytes = a.eligibleBytes
	report.ProtectedFiles = a.protectedFiles
	report.ProtectedBytes = a.protectedBytes
	report.Warnings = append([]string(nil), a.warnings...)

	report.Samples = make(map[Class][]string, len(a.samples))
	classes := make([]Class, 0, len(a.samples))
	for class := range a.samples {
		classes = append(classes, class)
	}
	sort.Slice(classes, func(i, j int) bool { return classes[i] < classes[j] })
	for _, class := range classes {
		values := append([]string(nil), a.samples[class]...)
		sort.Strings(values)
		report.Samples[class] = values
	}
	if io != nil {
		report.IO = io.Snapshot()
	}
	return report
}
