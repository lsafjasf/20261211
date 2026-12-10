package walfence

import (
	"context"
	"sync/atomic"
	"time"
)

type phase int

const (
	phaseActive phase = iota
	phaseFencing
)

// Config controls the durable WAL and group-commit batching.
type Config struct {
	Dir       string
	BatchWait time.Duration
	MaxBatch  int
	QueueSize int
}

func DefaultConfig(dir string) Config {
	return Config{
		Dir:       dir,
		BatchWait: 250 * time.Microsecond,
		MaxBatch:  256,
		QueueSize: 4096,
	}
}

// Token identifies a writer and the generation it acquired. Tokens are
// validated on every commit; a token from an old generation is rejected after
// a fence boundary.
type Token struct {
	WriterID   string `json:"writer_id"`
	Generation uint64 `json:"generation"`
}

// Writer is a convenience handle bound to one Token.
type Writer struct {
	store *Store
	token Token
}

func (w *Writer) Token() Token { return w.token }

func (w *Writer) Commit(ctx context.Context, idempotencyKey string, payload []byte) (Ack, error) {
	return w.store.Commit(ctx, w.token, idempotencyKey, payload)
}

func (w *Writer) Renew() (*Writer, error) {
	return w.store.AcquireWriter(w.token.WriterID)
}

// Ack is returned only after the record batch has been fsynced.
type Ack struct {
	LSN        uint64 `json:"lsn"`
	Generation uint64 `json:"generation"`
	WriterID   string `json:"writer_id"`
	Key        string `json:"idempotency_key"`
	Replayed   bool   `json:"replayed"`
}

// FenceResult describes one generation cutover and its measured rejection
// window.
type FenceResult struct {
	OldGeneration  uint64    `json:"old_generation"`
	NewGeneration  uint64    `json:"new_generation"`
	BoundaryLSN    uint64    `json:"boundary_lsn"`
	StartedAt      time.Time `json:"started_at"`
	EffectiveAt    time.Time `json:"effective_at"`
	RejectWindowMS float64   `json:"reject_window_ms"`
	FenceLatencyMS float64   `json:"fence_latency_ms"`
	MetadataError  string    `json:"metadata_error,omitempty"`
	Err            error     `json:"-"`
}

// Record is a decoded WAL record exposed after recovery or verification.
type Record struct {
	LSN        uint64 `json:"lsn"`
	Type       byte   `json:"type"`
	Generation uint64 `json:"generation"`
	WriterID   string `json:"writer_id"`
	Key        string `json:"key"`
	Payload    []byte `json:"payload"`
}

// Metrics contains process-wide counters used by the acceptance harness.
type Metrics struct {
	Committed          atomic.Uint64
	RejectedStale      atomic.Uint64
	RejectedSwitching  atomic.Uint64
	IdempotentReplays  atomic.Uint64
	Fences             atomic.Uint64
	BytesWritten       atomic.Uint64
	TornTailsRecovered atomic.Uint64
}

type commitResult struct {
	ack Ack
	err error
}

type commitCall struct {
	token   Token
	key     string
	payload []byte
	dkey    string
	lsn     uint64
	done    chan struct{}
	result  commitResult
}

type fenceCall struct {
	oldGen    uint64
	newGen    uint64
	startedAt time.Time
	reason    string
	res       chan FenceResult
}

type shutdownCall struct {
	res chan struct{}
}
