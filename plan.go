package orphan

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

// PlanEntry is one durable reclaim decision streamed to JSONL.
type PlanEntry struct {
	Path        string `json:"path"`
	Class       Class  `json:"class"`
	Reason      string `json:"reason"`
	SizeBytes   int64  `json:"size_bytes"`
	ModTimeNano int64  `json:"mod_time_unix_nano"`
	Inode       uint64 `json:"inode,omitempty"`
}

// PlanWriter keeps only a small buffered writer in memory. The full candidate
// set is never materialized as a Go slice or map.
type PlanWriter struct {
	mu     sync.Mutex
	file   *os.File
	writer *bufio.Writer
	path   string
	count  int64
	bytes  int64
	io     *IOCollector
	closed bool
}

func NewPlanWriter(stateDir string, io *IOCollector) (*PlanWriter, error) {
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		return nil, err
	}
	file, err := os.CreateTemp(stateDir, "orphan-plan-*.jsonl")
	if err != nil {
		return nil, err
	}
	return &PlanWriter{
		file:   file,
		writer: bufio.NewWriterSize(file, 64*1024),
		path:   file.Name(),
		io:     io,
	}, nil
}

func (w *PlanWriter) Append(entry PlanEntry) error {
	payload, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	payload = append(payload, '\n')

	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return ErrPlanInvalid
	}
	if _, err := w.writer.Write(payload); err != nil {
		return err
	}
	w.count++
	w.bytes += int64(len(payload))
	if w.io != nil {
		w.io.addPlanWrite(len(payload))
	}
	if w.count%256 == 0 {
		return w.writer.Flush()
	}
	return nil
}

func (w *PlanWriter) Path() string { return w.path }

func (w *PlanWriter) Counts() (int64, int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.count, w.bytes
}

func (w *PlanWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	if err := w.writer.Flush(); err != nil {
		_ = w.file.Close()
		return err
	}
	if err := w.file.Sync(); err != nil {
		_ = w.file.Close()
		return err
	}
	return w.file.Close()
}

// RemovePlan deletes a completed plan after successful reclaim. Callers may
// keep it for audit or move it to artifacts.
func RemovePlan(path string) error {
	if path == "" {
		return nil
	}
	return os.Remove(filepath.Clean(path))
}
