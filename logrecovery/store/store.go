// Package store implements the foreground log-serving state. Reads (including
// health probes) take only an RLock and never touch the WAL file on the hot
// path; recovery swaps a freshly built index in one atomic operation.
package store

import (
	"errors"
	"os"
	"sync"
	"sync/atomic"

	"logrecovery/wal"
)

// ErrNotFound is returned for unknown keys.
var ErrNotFound = errors.New("store: key not found")

// Record is one indexed log record with its payload and origin metadata.
type Record struct {
	Key       string
	Value     []byte
	LSN       uint64
	Committed bool
}

// Index is an immutable point-in-time snapshot built by recovery.
type Index struct {
	records map[string]Record
	maxLSN  uint64
}

// NewIndex returns an empty index ready for recovery to populate.
func NewIndex() *Index {
	return &Index{records: map[string]Record{}}
}

// Put inserts a record into a recovery-owned index before publication.
func (i *Index) Put(rec Record) error {
	i.records[rec.Key] = rec
	if rec.LSN > i.maxLSN {
		i.maxLSN = rec.LSN
	}
	return nil
}

// Lookup returns the record for key.
func (i *Index) Lookup(key string) (Record, bool) {
	rec, ok := i.records[key]
	return rec, ok
}

// Len returns the number of distinct keys in the index.
func (i *Index) Len() int { return len(i.records) }

// MaxLSN returns the highest validated LSN in the index.
func (i *Index) MaxLSN() uint64 { return i.maxLSN }

// Store is the foreground-visible log store.
type Store struct {
	path string
	w    *wal.Writer

	mu    sync.RWMutex
	index *Index

	nextLSN   atomic.Uint64
	probeOK   atomic.Uint64
	probeFail atomic.Uint64
	probeNS   atomic.Uint64
}

// Open opens (or creates) the store rooted at dir.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	w, err := wal.OpenWriter(dir + "/wal.log")
	if err != nil {
		return nil, err
	}
	s := &Store{path: dir, w: w}
	s.index = &Index{records: map[string]Record{}}
	return s, nil
}

// Path returns the on-disk directory.
func (s *Store) Path() string { return s.path }

// WALPath returns the WAL file path.
func (s *Store) WALPath() string { return s.path + "/wal.log" }

// Put durably appends a record and publishes it to the live index.
func (s *Store) Put(key string, value []byte) error {
	lsn := s.nextLSN.Add(1)
	frame := wal.Frame{Type: wal.TypeRecord, LSN: lsn, Data: encodeRecord(key, value)}
	if err := s.w.AppendCommitted(frame); err != nil {
		return err
	}
	rec := Record{Key: key, Value: append([]byte(nil), value...), LSN: lsn, Committed: true}
	s.mu.Lock()
	s.index.records[key] = rec
	if lsn > s.index.maxLSN {
		s.index.maxLSN = lsn
	}
	s.mu.Unlock()
	return nil
}

// Get serves a foreground read. It takes only the read lock and performs no
// file I/O, so recovery I/O on a separate descriptor cannot block it.
func (s *Store) Get(key string) (Record, error) {
	s.mu.RLock()
	rec, ok := s.index.Lookup(key)
	s.mu.RUnlock()
	if !ok {
		return Record{}, ErrNotFound
	}
	return rec, nil
}

// Install atomically publishes an index produced by recovery. Foreground reads
// keep using the old index until the pointer swap completes.
func (s *Store) Install(idx *Index) {
	s.mu.Lock()
	s.index = idx
	if idx.maxLSN > s.nextLSN.Load() {
		s.nextLSN.Store(idx.maxLSN)
	}
	s.mu.Unlock()
}

// Snapshot returns the current immutable index.
func (s *Store) Snapshot() *Index {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.index
}

// Probe runs one health query: a read-only lookup against the live index with
// latency accounting. It never returns an error caused by recovery state;
// only an actual store fault counts as failure.
func (s *Store) Probe(key string) (Record, error) {
	start := nanotime()
	rec, err := s.Get(key)
	elapsed := uint64(nanotime() - start)
	s.probeNS.Add(elapsed)
	if err != nil && !errors.Is(err, ErrNotFound) {
		s.probeFail.Add(1)
	} else {
		s.probeOK.Add(1)
	}
	return rec, err
}

// ProbeCounters returns successful, failed and cumulative-nanosecond counts.
func (s *Store) ProbeCounters() (ok, fail, totalNS uint64) {
	return s.probeOK.Load(), s.probeFail.Load(), s.probeNS.Load()
}

// Close releases foreground resources.
func (s *Store) Close() error { return s.w.Close() }
