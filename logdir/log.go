package logdir

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

type segmentRef struct {
	id     uint64
	bytes  int64
	sealed bool
}

type segmentFile struct {
	id   uint64
	path string
	file *os.File
}

type counters struct {
	Rolls             uint64
	ReclaimedSegments uint64
	PreallocAttempts  uint64
	PreallocSuccesses uint64
	PreallocFailures  uint64
	LastPreallocError string
	RecoveryNanos     int64
}

// Log is an append-only segmented log. It is safe for concurrent use.
type Log struct {
	mu sync.Mutex

	cfg          Config
	segments     []segmentRef
	current      *segmentFile
	currentID    uint64
	currentBytes int64
	spare        *segmentFile
	nextID       uint64

	stats  counters
	lock   *os.File
	closed bool
	broken error
}

// Open opens or creates a log directory. If a crash left an incomplete record,
// recovery truncates the logical tail at the last checksum-valid record.
func Open(cfg Config) (*Log, error) {
	if err := cfg.normalize(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cfg.Dir, 0o750); err != nil {
		return nil, err
	}
	lock, err := lockDir(cfg.Dir)
	if err != nil {
		return nil, err
	}
	l := &Log{cfg: cfg, lock: lock}
	if err := removeManifestTemps(cfg.Dir); err != nil {
		_ = unlockDir(l.lock)
		return nil, err
	}
	m, err := loadManifest(cfg.Dir)
	if errors.Is(err, os.ErrNotExist) {
		if err := l.createFresh(); err != nil {
			_ = unlockDir(l.lock)
			return nil, err
		}
		return l, nil
	}
	if err != nil {
		_ = unlockDir(l.lock)
		return nil, err
	}
	if err := l.recover(m); err != nil {
		_ = unlockDir(l.lock)
		return nil, err
	}
	return l, nil
}

func (l *Log) createFresh() error {
	ids, err := listSegmentIDs(l.cfg.Dir)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := os.Remove(filepath.Join(l.cfg.Dir, segmentName(id))); err != nil {
			return err
		}
	}
	seg, err := l.createSegment(1)
	if err != nil {
		return err
	}
	m := &manifest{
		Version:  manifestVer,
		Active:   1,
		Segments: []segmentMeta{{ID: 1}},
	}
	if err := writeManifest(l.cfg.Dir, m); err != nil {
		_ = seg.file.Close()
		_ = os.Remove(seg.path)
		return err
	}
	l.current = seg
	l.currentID = 1
	l.currentBytes = 0
	l.nextID = 2
	l.segments = []segmentRef{{id: 1}}
	return nil
}

func (l *Log) createSegment(id uint64) (*segmentFile, error) {
	path := filepath.Join(l.cfg.Dir, segmentName(id))
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return nil, err
	}
	if err := reserveFile(f, l.cfg.SegmentSize); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return nil, err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return nil, err
	}
	return &segmentFile{id: id, path: path, file: f}, nil
}

// Append makes one record durable before returning. It never acknowledges a
// write that was not fsynced.
func (l *Log) Append(payload []byte) (Position, error) {
	positions, err := l.AppendBatch([][]byte{payload})
	if err != nil {
		return Position{}, err
	}
	return positions[0], nil
}

// AppendBatch writes records in order and fsyncs at segment boundaries and
// once at the end. The whole batch is acknowledged only after the final sync.
func (l *Log) AppendBatch(payloads [][]byte) ([]Position, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil, ErrClosed
	}
	if l.broken != nil {
		return nil, l.broken
	}
	if len(payloads) == 0 {
		return nil, nil
	}
	for _, payload := range payloads {
		if len(payload) > maxFrameSize || encodedSize(payload) > l.cfg.SegmentSize {
			return nil, ErrRecordTooLarge
		}
	}
	total := int64(0)
	for _, payload := range payloads {
		total += encodedSize(payload)
	}
	if total <= l.cfg.rollLimit()-l.currentBytes &&
		total <= l.cfg.SegmentSize-l.currentBytes {
		return l.appendContiguousLocked(payloads, total)
	}

	positions := make([]Position, 0, len(payloads))
	written := false
	for _, payload := range payloads {
		size := encodedSize(payload)
		if l.currentBytes > 0 && l.currentBytes+size > l.cfg.rollLimit() {
			if err := l.syncCurrentLocked(); err != nil {
				l.broken = err
				return nil, err
			}
			if err := l.rollLocked(); err != nil {
				return nil, err
			}
		}
		off := l.currentBytes
		buf := make([]byte, size)
		encodeFrame(buf[:frameHeader], payload)
		copy(buf[frameHeader:], payload)
		if _, err := l.current.file.WriteAt(buf, off); err != nil {
			l.broken = fmt.Errorf("logdir: write segment %d: %w", l.currentID, err)
			return nil, l.broken
		}
		l.currentBytes += size
		written = true
		positions = append(positions, Position{
			Segment: l.currentID,
			Offset:  off,
			Length:  int32(len(payload)),
		})
	}
	if written {
		if err := l.syncCurrentLocked(); err != nil {
			l.broken = err
			return nil, err
		}
		l.segments[len(l.segments)-1].bytes = l.currentBytes
	}
	l.afterAppendLocked()
	return positions, nil
}

func (l *Log) appendContiguousLocked(payloads [][]byte, total int64) ([]Position, error) {
	start := l.currentBytes
	buf := make([]byte, total)
	positions := make([]Position, len(payloads))
	cursor := int64(0)
	for i, payload := range payloads {
		size := encodedSize(payload)
		encodeFrame(buf[cursor:cursor+size], payload)
		positions[i] = Position{
			Segment: l.currentID,
			Offset:  start + cursor,
			Length:  int32(len(payload)),
		}
		cursor += size
	}
	if _, err := l.current.file.WriteAt(buf, start); err != nil {
		l.broken = fmt.Errorf("logdir: write segment %d: %w", l.currentID, err)
		return nil, l.broken
	}
	l.currentBytes += total
	if err := l.syncCurrentLocked(); err != nil {
		l.broken = err
		return nil, err
	}
	l.segments[len(l.segments)-1].bytes = l.currentBytes
	l.afterAppendLocked()
	return positions, nil
}

func (l *Log) afterAppendLocked() {
	if l.currentBytes >= l.cfg.preallocLimit() && l.spare == nil {
		_ = l.preallocateLocked()
	}
}

func (l *Log) syncCurrentLocked() error {
	if l.current == nil {
		return ErrClosed
	}
	if err := syncData(l.current.file); err != nil {
		return fmt.Errorf("logdir: fsync segment %d: %w", l.currentID, err)
	}
	return nil
}

// Sync flushes the active segment and its manifest state.
func (l *Log) Sync() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return ErrClosed
	}
	if l.broken != nil {
		return l.broken
	}
	if err := l.syncCurrentLocked(); err != nil {
		return err
	}
	return l.persistManifestLocked()
}

// Close flushes the active segment, persists metadata and releases files.
func (l *Log) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil
	}
	var firstErr error
	if l.broken == nil && l.current != nil {
		if err := l.syncCurrentLocked(); err != nil {
			firstErr = err
		} else if err := l.persistManifestLocked(); err != nil {
			firstErr = err
		}
	}
	if l.current != nil {
		if err := l.current.file.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if l.spare != nil {
		_ = l.spare.file.Close()
		_ = os.Remove(l.spare.path)
		_ = syncDir(l.cfg.Dir)
	}
	if l.lock != nil {
		_ = unlockDir(l.lock)
		l.lock = nil
	}
	l.closed = true
	return firstErr
}

func (l *Log) persistManifestLocked() error {
	m := &manifest{Version: manifestVer, Active: l.currentID}
	m.Segments = make([]segmentMeta, len(l.segments))
	for i, ref := range l.segments {
		m.Segments[i] = segmentMeta{ID: ref.id, Bytes: ref.bytes, Sealed: ref.sealed}
	}
	return writeManifest(l.cfg.Dir, m)
}
