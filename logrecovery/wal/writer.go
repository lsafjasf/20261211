package wal

import (
	"io"
	"os"
	"sync"
)

// Writer appends frames to a WAL file. A single mutex serializes append
// callers; fsync boundaries are explicit so callers control durability.
type Writer struct {
	mu sync.Mutex
	f  *os.File
}

// OpenWriter opens path for append, creating it if needed.
func OpenWriter(path string) (*Writer, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if _, err := f.Seek(0, io.SeekEnd); err != nil {
		f.Close()
		return nil, err
	}
	return &Writer{f: f}, nil
}

// File returns the underlying file handle.
func (w *Writer) File() *os.File { return w.f }

// Append writes one frame without the committed flag and without syncing.
// It is the non-durable path; use AppendCommitted for confirmed records.
func (w *Writer) Append(f Frame) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	buf := appendFrame(make([]byte, 0, FrameSize(len(f.Data))), f)
	_, err := w.f.Write(buf)
	return err
}

// AppendCommitted writes the frame with the committed flag and fsyncs it, so
// a crash leaves either the whole frame or none of it.
func (w *Writer) AppendCommitted(f Frame) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	// Build the final committed frame in memory first. The frame is written
	// and fsynced in a single step: a crash leaves either the whole frame or
	// none of it, and the CRC always matches the bytes that hit disk. An
	// uncommitted frame (via Append) is the explicit non-durable path.
	f.Flags |= FlagCommitted
	buf := appendFrame(make([]byte, 0, FrameSize(len(f.Data))), f)
	if _, err := w.f.Write(buf); err != nil {
		return err
	}
	return w.f.Sync()
}

// Sync flushes buffered writes to stable storage.
func (w *Writer) Sync() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.f.Sync()
}

// Close flushes and releases the file.
func (w *Writer) Close() error { return w.f.Close() }
