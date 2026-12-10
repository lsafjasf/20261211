package rollout

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"searchswitch/internal/search"
)

const (
	DefaultRampDuration     = 8 * time.Second
	MaxRampDuration         = 10 * time.Second
	DefaultRetention        = 30 * time.Minute
	DefaultMaxP99           = 100 * time.Millisecond
	DefaultMinLatencySample = 200
)

var (
	ErrRampInProgress   = errors.New("rollout: ramp already in progress")
	ErrRampAborted      = errors.New("rollout: ramp aborted")
	ErrRetentionExpired = errors.New("rollout: old view retention expired")
	ErrP99Exceeded      = errors.New("rollout: query p99 exceeded limit")
)

// View is the immutable query surface required by the router.
type View interface {
	Name() string
	Query(context.Context, string, int) ([]search.Hit, error)
	Fingerprint() string
	MemoryBytes() int64
	SetReadOnly()
	ReadOnly() bool
}

type Config struct {
	RampDuration      time.Duration
	BatchPercent      int
	MaxP99            time.Duration
	MinLatencySamples int
	Retention         time.Duration
}

func (c Config) normalized() (Config, error) {
	if c.RampDuration == 0 {
		c.RampDuration = DefaultRampDuration
	}
	if c.RampDuration < 0 || c.RampDuration > MaxRampDuration {
		return Config{}, fmt.Errorf("rollout: ramp duration must be in (0, %s]", MaxRampDuration)
	}
	if c.BatchPercent == 0 {
		c.BatchPercent = 5
	}
	if c.BatchPercent < 1 || c.BatchPercent > 100 {
		return Config{}, errors.New("rollout: batch percent must be in [1, 100]")
	}
	if c.MaxP99 == 0 {
		c.MaxP99 = DefaultMaxP99
	}
	if c.MaxP99 < 0 || c.MaxP99 > DefaultMaxP99 {
		return Config{}, fmt.Errorf("rollout: max p99 must not exceed %s", DefaultMaxP99)
	}
	if c.MinLatencySamples == 0 {
		c.MinLatencySamples = DefaultMinLatencySample
	}
	if c.MinLatencySamples < 0 {
		return Config{}, errors.New("rollout: min latency samples must be non-negative")
	}
	if c.Retention == 0 {
		c.Retention = DefaultRetention
	}
	if c.Retention < 0 {
		return Config{}, errors.New("rollout: retention must be non-negative")
	}
	return c, nil
}

type Phase string

const (
	PhaseOldOnly    Phase = "old-only"
	PhaseRamping    Phase = "ramping"
	PhaseNewOnly    Phase = "new-only"
	PhaseRolledBack Phase = "rolled-back"
	PhaseRetired    Phase = "retired"
)

type routeState struct {
	epoch     uint64
	old       View
	new       View
	newWeight uint32
	phase     Phase
}

// Router atomically switches a request between two immutable views. A query
// selects exactly one view from a state snapshot and never fans out.
type Router struct {
	cfg       Config
	state     atomic.Pointer[routeState]
	latencies *latencyRing

	requests    atomic.Uint64
	oldRequests atomic.Uint64
	newRequests atomic.Uint64

	mu                sync.Mutex
	abort             chan struct{}
	retentionTimer    *time.Timer
	retentionDeadline time.Time
}

func NewRouter(cfg Config, old, new View) (*Router, error) {
	cfg, err := cfg.normalized()
	if err != nil {
		return nil, err
	}
	if old == nil || new == nil {
		return nil, errors.New("rollout: old and new views are required")
	}
	if old.Name() == new.Name() {
		return nil, errors.New("rollout: view names must differ")
	}
	if old.Fingerprint() == "" || old.Fingerprint() != new.Fingerprint() {
		return nil, errors.New("rollout: view fingerprints differ")
	}
	if old.MemoryBytes() <= 0 || new.MemoryBytes() > old.MemoryBytes()/4 {
		return nil, errors.New("rollout: new view exceeds the 25% extra-space budget")
	}

	router := &Router{cfg: cfg, latencies: newLatencyRing()}
	router.state.Store(&routeState{
		epoch: 1,
		old:   old,
		new:   new,
		phase: PhaseOldOnly,
	})
	return router, nil
}

type QueryRequest struct {
	RequestID string
	Query     string
	Limit     int
}

type QueryResponse struct {
	View             string       `json:"view"`
	Hits             []search.Hit `json:"hits"`
	TookMilliseconds float64      `json:"took_ms"`
}

func (r *Router) Query(ctx context.Context, req QueryRequest) (QueryResponse, error) {
	if req.RequestID == "" {
		return QueryResponse{}, errors.New("rollout: request_id is required")
	}
	start := time.Now()
	state := r.state.Load()
	view := state.old
	toNew := false
	if state.new != nil && (state.old == nil || requestBucket(req.RequestID) < state.newWeight) {
		view = state.new
		toNew = true
	}
	if view == nil {
		return QueryResponse{}, errors.New("rollout: no view available")
	}

	hits, err := view.Query(ctx, req.Query, req.Limit)
	elapsed := time.Since(start)
	r.latencies.record(elapsed)
	r.requests.Add(1)
	if toNew {
		r.newRequests.Add(1)
	} else {
		r.oldRequests.Add(1)
	}
	return QueryResponse{
		View:             view.Name(),
		Hits:             hits,
		TookMilliseconds: float64(elapsed.Nanoseconds()) / 1e6,
	}, err
}

func requestBucket(requestID string) uint32 {
	const (
		offset = 14695981039346656037
		prime  = 1099511628211
	)
	hash := uint64(offset)
	for i := 0; i < len(requestID); i++ {
		hash ^= uint64(requestID[i])
		hash *= prime
	}
	return uint32(hash % 10000)
}
