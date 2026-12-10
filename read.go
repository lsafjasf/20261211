package walcap

import (
	"context"
	"fmt"
	"sort"
)

type ReadStats struct {
	Records    int
	Bytes      int64
	DurableSeq uint64
}

// ReadCommitted replays only records at or below the durable sequence
// watermark captured when the call starts. Complete but not-yet-fsynced tail
// frames are never visible.
func (w *WAL) ReadCommitted(ctx context.Context, fn func(seq uint64, payload []byte) error) (ReadStats, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	w.mu.Lock()
	if err := w.fatal; err != nil {
		w.mu.Unlock()
		return ReadStats{}, err
	}
	watermark := w.durableSeq
	ids := make([]uint64, 0, len(w.segments))
	for _, seg := range w.segments {
		ids = append(ids, seg.id)
	}
	w.mu.Unlock()

	stats := ReadStats{DurableSeq: watermark}
	if watermark == 0 {
		return stats, nil
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	var expected uint64 = 1
	stopped := false
	for index, id := range ids {
		if stopped {
			break
		}
		if err := ctx.Err(); err != nil {
			return stats, err
		}
		allowTorn := index == len(ids)-1
		_, err := scanSegment(segmentPath(w.opts.Dir, id), id,
			w.opts.MaxRecordBytes, allowTorn, func(seq uint64, payload []byte) error {
				if seq > watermark {
					stopped = true
					return errStopScan
				}
				if seq != expected {
					return fmt.Errorf("%w: visible sequence %d, want %d",
						ErrCorrupt, seq, expected)
				}
				expected++
				stats.Records++
				stats.Bytes += int64(recordHeaderSize + len(payload))
				if err := ctx.Err(); err != nil {
					return err
				}
				return fn(seq, payload)
			})
		if err != nil {
			return stats, err
		}
	}
	if !stopped && expected <= watermark {
		return stats, fmt.Errorf("%w: durable prefix ends at %d, want %d",
			ErrCorrupt, expected-1, watermark)
	}
	return stats, nil
}
