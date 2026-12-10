package logdir

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

func (l *Log) preallocateLocked() error {
	if l.spare != nil {
		return nil
	}
	var lastErr error
	for attempt := 0; attempt < l.cfg.PreallocRetries; attempt++ {
		id := l.nextID
		l.stats.PreallocAttempts++
		seg, err := l.createSegment(id)
		if err != nil {
			lastErr = err
			l.stats.PreallocFailures++
			_ = os.Remove(filepath.Join(l.cfg.Dir, segmentName(id)))
			if attempt+1 < l.cfg.PreallocRetries && l.cfg.PreallocRetryDelay > 0 {
				time.Sleep(l.cfg.PreallocRetryDelay)
			}
			continue
		}
		l.stats.PreallocSuccesses++
		l.spare = seg
		l.nextID++
		return nil
	}
	if lastErr == nil {
		lastErr = ErrPreallocation
	}
	l.stats.LastPreallocError = lastErr.Error()
	return fmt.Errorf("%w: %v", ErrPreallocation, lastErr)
}

// rollLocked seals the current segment and atomically makes the preallocated
// successor active. The manifest is durable before any write reaches the new
// segment, so a crash can never send acknowledged writes back to a sealed file.
func (l *Log) rollLocked() error {
	if l.spare == nil {
		if err := l.preallocateLocked(); err != nil {
			return err
		}
	}
	if err := l.syncCurrentLocked(); err != nil {
		return err
	}
	next := l.spare
	old := l.current
	oldBytes := l.currentBytes

	nextSegments := make([]segmentRef, len(l.segments), len(l.segments)+1)
	copy(nextSegments, l.segments)
	nextSegments[len(nextSegments)-1].bytes = oldBytes
	nextSegments[len(nextSegments)-1].sealed = true
	nextSegments = append(nextSegments, segmentRef{id: next.id})
	m := &manifest{Version: manifestVer, Active: next.id}
	m.Segments = make([]segmentMeta, len(nextSegments))
	for i, ref := range nextSegments {
		m.Segments[i] = segmentMeta{ID: ref.id, Bytes: ref.bytes, Sealed: ref.sealed}
	}
	if err := writeManifest(l.cfg.Dir, m); err != nil {
		return err
	}

	l.segments = nextSegments
	l.current = next
	l.currentID = next.id
	l.currentBytes = 0
	l.spare = nil
	l.stats.Rolls++

	_ = old.file.Truncate(oldBytes)
	_ = old.file.Close()
	l.pruneLocked()
	return nil
}

func (l *Log) pruneLocked() error {
	if len(l.segments) <= 1 {
		return nil
	}
	drop := 0
	if l.cfg.RetainSegments > 0 {
		for len(l.segments)-drop > l.cfg.RetainSegments && drop < len(l.segments)-1 {
			drop++
		}
	}
	if l.cfg.RetainBytes > 0 {
		total := int64(0)
		for _, ref := range l.segments[drop:] {
			total += ref.bytes
		}
		for drop < len(l.segments)-1 && total > l.cfg.RetainBytes {
			total -= l.segments[drop].bytes
			drop++
		}
	}
	if drop == 0 {
		return nil
	}

	kept := make([]segmentRef, len(l.segments)-drop)
	copy(kept, l.segments[drop:])
	m := &manifest{Version: manifestVer, Active: l.currentID}
	m.Segments = make([]segmentMeta, len(kept))
	for i, ref := range kept {
		m.Segments[i] = segmentMeta{ID: ref.id, Bytes: ref.bytes, Sealed: ref.sealed}
	}
	if err := writeManifest(l.cfg.Dir, m); err != nil {
		return err
	}
	removed := append([]segmentRef(nil), l.segments[:drop]...)
	l.segments = kept
	l.stats.ReclaimedSegments += uint64(len(removed))
	for _, ref := range removed {
		_ = os.Remove(filepath.Join(l.cfg.Dir, segmentName(ref.id)))
	}
	return nil
}
