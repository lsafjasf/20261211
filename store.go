package walfence

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Store is a durable, generation-fenced WAL. All durable appends and fence
// boundaries are serialized by one committer goroutine.
type Store struct {
	cfg Config

	stateMu       sync.RWMutex
	generation    uint64
	phase         phase
	fenceBoundary uint64
	closed        bool

	file    *os.File
	nextLSN uint64

	commitCh   chan *commitCall
	fenceCh    chan *fenceCall
	shutdownCh chan *shutdownCall
	closedCh   chan struct{}
	doneCh     chan struct{}

	dedupMu   sync.Mutex
	dedup     map[string]Ack
	inflight  map[string]*commitCall
	fenceMu   sync.Mutex
	commitWG  sync.WaitGroup
	closeOnce sync.Once

	metrics   Metrics
	recovered []Frame
}

// Open recovers the WAL, truncates a torn tail, rebuilds idempotency state,
// and starts the group-commit committer.
func Open(cfg Config) (*Store, error) {
	if cfg.Dir == "" {
		return nil, ErrInvalidRequest
	}
	if cfg.BatchWait <= 0 {
		cfg.BatchWait = 250 * time.Microsecond
	}
	if cfg.MaxBatch <= 0 {
		cfg.MaxBatch = 256
	}
	if cfg.QueueSize <= 0 {
		cfg.QueueSize = 4096
	}
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return nil, err
	}

	frames, maxLSN, torn, err := recoverDirectory(cfg.Dir)
	if err != nil {
		return nil, err
	}

	path := walPath(cfg.Dir)
	_, statErr := os.Stat(path)
	fileExisted := statErr == nil
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	if !fileExisted {
		if err := syncDirectory(cfg.Dir); err != nil {
			_ = f.Close()
			return nil, err
		}
	}

	s := &Store{
		cfg:        cfg,
		generation: 1,
		phase:      phaseActive,
		file:       f,
		nextLSN:    maxLSN + 1,
		commitCh:   make(chan *commitCall, cfg.QueueSize),
		fenceCh:    make(chan *fenceCall, 1),
		shutdownCh: make(chan *shutdownCall, 1),
		closedCh:   make(chan struct{}),
		doneCh:     make(chan struct{}),
		dedup:      make(map[string]Ack),
		inflight:   make(map[string]*commitCall),
		recovered:  frames,
	}
	if torn {
		s.metrics.TornTailsRecovered.Add(1)
	}

	for _, frame := range frames {
		switch frame.Type {
		case recordFence:
			if frame.Generation > s.generation {
				s.generation = frame.Generation
				s.fenceBoundary = frame.LSN
			}
		case recordData:
			key := dedupKey(frame.WriterID, frame.Key)
			if _, exists := s.dedup[key]; !exists {
				s.dedup[key] = Ack{
					LSN:        frame.LSN,
					Generation: frame.Generation,
					WriterID:   frame.WriterID,
					Key:        frame.Key,
				}
			}
		}
	}

	go s.runCommitter()
	return s, nil
}

func dedupKey(writerID, key string) string {
	return writerID + "\x00" + key
}

func (s *Store) Generation() uint64 {
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()
	return s.generation
}

func (s *Store) Phase() string {
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()
	if s.phase == phaseFencing {
		return "fencing"
	}
	return "active"
}

func (s *Store) Metrics() *Metrics { return &s.metrics }

// RecoveredRecords returns a copy of all valid frames replayed at Open.
func (s *Store) RecoveredRecords() []Record {
	out := make([]Record, 0, len(s.recovered))
	for _, frame := range s.recovered {
		out = append(out, Record{
			LSN:        frame.LSN,
			Type:       frame.Type,
			Generation: frame.Generation,
			WriterID:   frame.WriterID,
			Key:        frame.Key,
			Payload:    append([]byte(nil), frame.Payload...),
		})
	}
	return out
}

// AcquireWriter returns a writer bound to the current generation.
func (s *Store) AcquireWriter(writerID string) (*Writer, error) {
	if writerID == "" {
		return nil, fmt.Errorf("%w: writer id is empty", ErrInvalidRequest)
	}
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()
	if s.closed {
		return nil, ErrClosed
	}
	if s.phase == phaseFencing {
		s.metrics.RejectedSwitching.Add(1)
		return nil, ErrFenceInProgress
	}
	return &Writer{store: s, token: Token{WriterID: writerID, Generation: s.generation}}, nil
}

// Commit appends and fsyncs one idempotent record. A successful Ack means the
// record is durable and will survive process restart.
func (s *Store) Commit(ctx context.Context, token Token, idempotencyKey string, payload []byte) (Ack, error) {
	if err := validateToken(token); err != nil {
		s.metrics.RejectedStale.Add(1)
		return Ack{}, err
	}
	if idempotencyKey == "" {
		return Ack{}, fmt.Errorf("%w: idempotency key is empty", ErrInvalidRequest)
	}
	if len(payload) > maxPayloadLen {
		return Ack{}, fmt.Errorf("%w: payload too large", ErrInvalidRequest)
	}
	if err := ctx.Err(); err != nil {
		return Ack{}, err
	}

	s.stateMu.RLock()
	if s.closed {
		s.stateMu.RUnlock()
		return Ack{}, ErrClosed
	}
	currentGeneration := s.generation
	currentPhase := s.phase
	s.commitWG.Add(1)
	s.stateMu.RUnlock()
	defer s.commitWG.Done()

	if token.Generation != currentGeneration {
		s.metrics.RejectedStale.Add(1)
		return Ack{}, ErrStaleGeneration
	}
	if currentPhase == phaseFencing {
		s.metrics.RejectedSwitching.Add(1)
		return Ack{}, ErrFenceInProgress
	}

	dkey := dedupKey(token.WriterID, idempotencyKey)
	s.dedupMu.Lock()
	if ack, ok := s.dedup[dkey]; ok {
		s.dedupMu.Unlock()
		ack.Replayed = true
		s.metrics.IdempotentReplays.Add(1)
		return ack, nil
	}
	if call, ok := s.inflight[dkey]; ok {
		s.dedupMu.Unlock()
		select {
		case <-call.done:
			if call.result.err != nil {
				return Ack{}, call.result.err
			}
			ack := call.result.ack
			ack.Replayed = true
			s.metrics.IdempotentReplays.Add(1)
			return ack, nil
		case <-ctx.Done():
			return Ack{}, ctx.Err()
		}
	}

	call := &commitCall{
		token:   token,
		key:     idempotencyKey,
		payload: append([]byte(nil), payload...),
		dkey:    dkey,
		done:    make(chan struct{}),
	}
	s.inflight[dkey] = call
	s.dedupMu.Unlock()

	select {
	case s.commitCh <- call:
	case <-s.closedCh:
		s.removeInflight(call)
		return Ack{}, ErrClosed
	case <-ctx.Done():
		s.removeInflight(call)
		return Ack{}, ctx.Err()
	}

	select {
	case <-call.done:
		if call.result.err != nil {
			return Ack{}, call.result.err
		}
		return call.result.ack, nil
	case <-ctx.Done():
		return Ack{}, ctx.Err()
	}
}

func validateToken(token Token) error {
	if token.WriterID == "" || token.Generation == 0 {
		return fmt.Errorf("%w: missing writer id or generation", ErrInvalidToken)
	}
	return nil
}

func (s *Store) removeInflight(call *commitCall) {
	s.dedupMu.Lock()
	if current, ok := s.inflight[call.dkey]; ok && current == call {
		delete(s.inflight, call.dkey)
	}
	s.dedupMu.Unlock()
}

func (s *Store) completeCall(call *commitCall, ack Ack, err error) {
	s.dedupMu.Lock()
	delete(s.inflight, call.dkey)
	if err == nil {
		s.dedup[call.dkey] = ack
	}
	s.dedupMu.Unlock()
	call.result = commitResult{ack: ack, err: err}
	close(call.done)
}

// Dir returns the WAL directory.
func (s *Store) Dir() string { return s.cfg.Dir }

// MetadataPath returns the persisted generation manifest path.
func (s *Store) MetadataPath() string { return filepath.Join(s.cfg.Dir, metadataFileName) }

// Close flushes queued work, closes the WAL, and waits for active commits.
func (s *Store) Close() error {
	s.stateMu.Lock()
	if s.closed {
		s.stateMu.Unlock()
		return nil
	}
	s.closed = true
	s.stateMu.Unlock()
	s.closeOnce.Do(func() { close(s.closedCh) })

	s.commitWG.Wait()
	shutdown := &shutdownCall{res: make(chan struct{}, 1)}
	select {
	case s.shutdownCh <- shutdown:
	case <-time.After(10 * time.Second):
		return fmt.Errorf("walfence: committer shutdown timeout")
	}
	select {
	case <-shutdown.res:
	case <-s.doneCh:
	}
	return nil
}
