// Package recovery runs WAL recovery in an isolated mode: it opens its own
// read-only file descriptor, builds a replacement index off the foreground
// hot path, throttles its read bandwidth, and only touches shared state in a
// single atomic index swap. Integrity failures abort recovery — availability
// is never restored at the cost of confirmed records.
package recovery

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync/atomic"
	"time"

	"logrecovery/store"
	"logrecovery/wal"
)

// Mode names the recovery isolation mode reported in metrics and logs.
const Mode = "isolated-readonly"

// Config controls a recovery run.
type Config struct {
	// BandwidthFraction caps recovery bytes/sec relative to the measured
	// unthrottled baseline (0.3 = 30%).
	BandwidthFraction float64
	// Deadline bounds the whole recovery window.
	Deadline time.Duration
	// ReadQuantum is the granularity of throttled reads.
	ReadQuantum int
}

// DefaultConfig returns the SLO-aligned configuration: 30% bandwidth, 30 s.
func DefaultConfig() Config {
	return Config{BandwidthFraction: 0.30, Deadline: 30 * time.Second, ReadQuantum: 64 * 1024}
}

// Stats describes one recovery run.
type Stats struct {
	Mode             string
	BytesRead        int64
	FramesValid      int64
	FramesRejected   int64
	TornBytes        int64
	RecordsRecovered int64
	GapsDetected     int64
	DuplicateLSNs    int64
	Uncommitted      int64
	BaselineBPS      float64
	CappedBPS        float64
	Duration         time.Duration
	Completed        bool
	AbortReason      string
}

// IntegrityError marks a confirmed-record integrity failure. Recovery aborts
// rather than publishing a partial or questionable index.
type IntegrityError struct{ reason string }

func (e *IntegrityError) Error() string { return "recovery: integrity failure: " + e.reason }

// Runner executes recovery against a store without sharing its file handle.
type Runner struct {
	st   *store.Store
	cfg  Config
	stat atomic.Pointer[Stats]
}

// NewRunner creates a recovery runner for st.
func NewRunner(st *store.Store, cfg Config) *Runner {
	if cfg.BandwidthFraction <= 0 || cfg.BandwidthFraction > 1 {
		cfg = DefaultConfig()
	}
	if cfg.ReadQuantum <= 0 {
		cfg.ReadQuantum = 64 * 1024
	}
	return &Runner{st: st, cfg: cfg}
}

// Stats returns the latest run statistics (nil before the first run).
func (r *Runner) Stats() *Stats { return r.stat.Load() }

// rateLimitedReader wraps a read-only file with the token bucket while
// counting every byte. It is a distinct handle from the foreground writer.
type rateLimitedReader struct {
	f       *os.File
	bucket  *tokenBucket
	ctx     context.Context
	quantum int
	read    *int64
}

func (l *rateLimitedReader) Read(p []byte) (int, error) {
	// Cap each underlying read at one quantum, acquire an affordable grant,
	// then refund the unused portion on a short read or EOF.
	want := len(p)
	if want > l.quantum {
		want = l.quantum
	}
	grant, err := l.bucket.acquire(l.ctx, want)
	if err != nil {
		return 0, err
	}
	n, err := l.f.Read(p[:want])
	l.bucket.release(grant, n)
	atomic.AddInt64(l.read, int64(n))
	return n, err
}

// Run performs the full recovery sequence and returns its stats.
func (r *Runner) Run(ctx context.Context) (*Stats, error) {
	ctx, cancel := context.WithTimeout(ctx, r.cfg.Deadline)
	defer cancel()

	started := time.Now()
	st := Stats{Mode: Mode, CappedBPS: 0}

	// Isolation point: independent O_RDONLY descriptor, no writer sharing.
	f, err := os.OpenFile(r.st.WALPath(), os.O_RDONLY, 0)
	if err != nil {
		st.AbortReason = err.Error()
		r.stat.Store(&st)
		return nil, err
	}
	defer f.Close()

	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}

	baseline, err := r.measureBaseline(ctx, f, size)
	if err != nil {
		st.AbortReason = err.Error()
		r.stat.Store(&st)
		return nil, err
	}
	st.BaselineBPS = baseline
	st.CappedBPS = baseline * r.cfg.BandwidthFraction

	// Open a fresh descriptor for the actual scan. The baseline descriptor's
	// buffered position must not leak into recovery, and a separate handle
	// also guarantees foreground I/O is unaffected by recovery state.
	scanFile, err := os.OpenFile(r.st.WALPath(), os.O_RDONLY, 0)
	if err != nil {
		st.AbortReason = err.Error()
		r.stat.Store(&st)
		return nil, err
	}
	defer scanFile.Close()
	var bytesRead int64
	src := &rateLimitedReader{
		f: scanFile, bucket: newTokenBucket(st.CappedBPS), ctx: ctx,
		quantum: r.cfg.ReadQuantum, read: &bytesRead,
	}

	idx := &IndexBuilder{idx: store.NewIndex()}
	rd := wal.NewReader(src)
	var prevLSN uint64
	havePrev := false

scan:
	for {
		frame, err := rd.Next()
		switch {
		case err == nil:
		case errors.Is(err, io.EOF):
			break scan
		case errors.Is(err, wal.ErrTruncated):
			// Torn tail: expected after crash. Stop the scan cleanly; the
			// torn bytes are accounted for and surfaced.
			break scan
		default:
			st.AbortReason = err.Error()
			r.stat.Store(&st)
			return nil, err
		}

		if frame.Type != wal.TypeRecord {
			continue
		}
		// Decode and validate payload before any sequence decision, so a
		// corrupt confirmed record cannot be masked as an uncommitted one.
		key, value, derr := store.DecodeRecord(frame.Data)
		if derr != nil {
			ie := &IntegrityError{reason: fmt.Sprintf("lsn %d payload: %v", frame.LSN, derr)}
			st.AbortReason = ie.Error()
			r.stat.Store(&st)
			return nil, ie
		}
		if !frame.Committed() {
			// Uncommitted frames are never confirmed records; skip but count.
			st.Uncommitted++
			continue
		}
		// LSN continuity is enforced only across committed (confirmed) frames.
		if havePrev {
			if frame.LSN == prevLSN {
				st.DuplicateLSNs++
				continue
			}
			if frame.LSN != prevLSN+1 {
				st.GapsDetected++
				ie := &IntegrityError{reason: fmt.Sprintf("lsn gap: expected %d, got %d", prevLSN+1, frame.LSN)}
				st.AbortReason = ie.Error()
				r.stat.Store(&st)
				return nil, ie
			}
		}
		prevLSN = frame.LSN
		havePrev = true
		if err := idx.add(store.Record{Key: key, Value: value, LSN: frame.LSN, Committed: true}); err != nil {
			st.AbortReason = err.Error()
			r.stat.Store(&st)
			return nil, err
		}
		st.FramesValid++
		st.RecordsRecovered++
	}

	if rd.TornBytes() > 0 {
		st.TornBytes = int64(rd.TornBytes())
	}
	st.FramesRejected = int64(rd.RejectedFrames())

	// Verify the rebuilt index against every confirmed expectation before
	// publishing. A mismatch aborts; the old live index keeps serving.
	if err := idx.verify(); err != nil {
		st.AbortReason = err.Error()
		r.stat.Store(&st)
		return nil, err
	}

	// One atomic publication; foreground reads never observed a partial state.
	r.st.Install(idx.build())

	st.BytesRead = bytesRead
	st.Duration = time.Since(started)
	if st.Duration > r.cfg.Deadline {
		st.AbortReason = "recovery exceeded deadline"
		r.stat.Store(&st)
		return nil, &IntegrityError{reason: st.AbortReason}
	}
	st.Completed = true
	r.stat.Store(&st)
	return &st, nil
}

// measureBaseline times an unthrottled sequential read of the WAL to derive
// the cap (30% of baseline). The read uses this recovery descriptor only.
func (r *Runner) measureBaseline(ctx context.Context, f *os.File, size int64) (float64, error) {
	if size == 0 {
		return float64(1 << 20), nil // empty WAL: nominal cap
	}
	buf := make([]byte, r.cfg.ReadQuantum)
	start := time.Now()
	total := 0
	for total < int(size) {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		n, err := f.Read(buf)
		total += n
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return 0, err
		}
	}
	elapsed := time.Since(start).Seconds()
	if elapsed <= 0 {
		elapsed = 1e-6
	}
	return float64(total) / elapsed, nil
}
