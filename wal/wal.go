package wal

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

type Stats struct {
	QueuedChunks  int
	ActiveWriters int
	BytesWritten  int64
	RequestsDone  int64
	MaxWaitNanos  int64
	WorkerError   error
}

type WAL struct {
	cfg   Config
	file  *os.File
	sched Scheduler

	wake   chan struct{}
	closed chan struct{}

	closeOnce     sync.Once
	closeFileOnce sync.Once
	closeFileErr  error
	admissionMu   sync.Mutex
	closing       bool
	wg            sync.WaitGroup

	seq atomic.Uint64

	bytesWritten atomic.Int64
	requestsDone atomic.Int64
	maxWaitNanos atomic.Int64

	errMu     sync.Mutex
	workerErr error
}

func Open(cfg Config) (*WAL, error) {
	normalized, err := cfg.normalized()
	if err != nil {
		return nil, err
	}
	file, err := os.OpenFile(normalized.Path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("wal: open segment %q: %w", normalized.Path, err)
	}

	w := &WAL{
		cfg:    normalized,
		file:   file,
		sched:  newScheduler(normalized.Mode),
		wake:   make(chan struct{}, 1),
		closed: make(chan struct{}),
	}
	w.wg.Add(1)
	go w.run()
	return w, nil
}

func (w *WAL) Append(writer string, payload []byte) error {
	if len(writer) == 0 || len(writer) > 65535 {
		return ErrInvalidWriter
	}
	if len(payload) > w.cfg.MaxPayloadBytes {
		return ErrPayloadTooLarge
	}

	request, err := newRequest(writer, w.seq.Add(1), payload, w.cfg.ChunkBytes)
	if err != nil {
		return err
	}

	w.admissionMu.Lock()
	if w.closing {
		w.admissionMu.Unlock()
		return ErrClosed
	}
	for _, chunk := range request.Entries {
		w.sched.Enqueue(chunk)
	}
	w.admissionMu.Unlock()

	w.signal()
	return request.wait()
}

func (w *WAL) Close() error {
	w.admissionMu.Lock()
	w.closing = true
	w.closeOnce.Do(func() { close(w.closed) })
	w.admissionMu.Unlock()

	w.signal()
	w.wg.Wait()

	w.closeFileOnce.Do(func() {
		w.closeFileErr = w.file.Close()
	})
	w.errMu.Lock()
	workerErr := w.workerErr
	w.errMu.Unlock()
	return errors.Join(workerErr, w.closeFileErr)
}

func (w *WAL) Stats() Stats {
	w.errMu.Lock()
	workerErr := w.workerErr
	w.errMu.Unlock()
	return Stats{
		QueuedChunks:  w.sched.Len(),
		ActiveWriters: w.sched.WriterCount(),
		BytesWritten:  w.bytesWritten.Load(),
		RequestsDone:  w.requestsDone.Load(),
		MaxWaitNanos:  w.maxWaitNanos.Load(),
		WorkerError:   workerErr,
	}
}

func (w *WAL) Path() string { return w.cfg.Path }

func (w *WAL) signal() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *WAL) setWorkerError(err error) {
	w.errMu.Lock()
	if w.workerErr == nil {
		w.workerErr = err
	}
	w.errMu.Unlock()
}

func (w *WAL) recordCompletion(request *Request) {
	wait := time.Since(request.EnqueuedAt).Nanoseconds()
	w.requestsDone.Add(1)
	for {
		current := w.maxWaitNanos.Load()
		if wait <= current || w.maxWaitNanos.CompareAndSwap(current, wait) {
			break
		}
	}
}

func (w *WAL) isClosing() bool {
	w.admissionMu.Lock()
	defer w.admissionMu.Unlock()
	return w.closing
}
