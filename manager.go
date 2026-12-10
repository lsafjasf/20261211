package certsrv

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

var (
	// ErrEmptyCertificate is returned when Rotate is called without a TLS certificate.
	ErrEmptyCertificate = errors.New("certsrv: certificate must not be empty")
	// ErrDuplicateGeneration is returned when the new generation already exists.
	ErrDuplicateGeneration = errors.New("certsrv: generation id already exists")
	// ErrManagerStopped is returned after the manager has been stopped.
	ErrManagerStopped = errors.New("certsrv: manager stopped")
)

// Generation is one certificate generation. Only one generation is "active"
// (served on new handshakes); retired generations stay loaded until their
// retirement deadline so existing connections are never forced to break.
type Generation struct {
	// ID is the unique, monotonically increasing generation identifier.
	ID string
	// Certificate is the parsed certificate chain. Leaf is populated when nil.
	Certificate tls.Certificate
	// Leaf is the parsed end-entity certificate, cached for fast selection.
	Leaf *x509.Certificate
	// RetireAt is zero for the active generation, otherwise the deadline after
	// which the generation is unloaded.
	RetireAt time.Time
}

// snapshot is an immutable view of all currently loaded generations. Every
// rotation or retirement produces a fresh snapshot and swaps the pointer
// atomically, so readers never take a lock and never observe a partial state.
type snapshot struct {
	active     *Generation
	generation map[string]*Generation
	order      []*Generation
}

// Manager owns the certificate generations of one TLS endpoint.
type Manager struct {
	retireTTL time.Duration
	metrics   *Metrics

	current atomic.Pointer[snapshot]

	mu      sync.Mutex
	stopped bool
	stopCh  chan struct{}
	wg      sync.WaitGroup
}

// Option configures a Manager.
type Option func(*Manager)

// WithRetireTTL overrides the default 30 minute coexistence window.
func WithRetireTTL(ttl time.Duration) Option {
	return func(m *Manager) { m.retireTTL = ttl }
}

// WithMetrics wires a shared Metrics registry into the manager.
func WithMetrics(metrics *Metrics) Option {
	return func(m *Manager) { m.metrics = metrics }
}

// NewManager builds a manager whose first generation is gen. Later generations
// are installed with Rotate. The previous generation stays reachable for
// existing connections and is unloaded retireTTL after the switch.
func NewManager(gen Generation, opts ...Option) (*Manager, error) {
	if err := validateGeneration(gen); err != nil {
		return nil, err
	}
	prepareGeneration(&gen)

	m := &Manager{
		retireTTL: 30 * time.Minute,
		stopCh:    make(chan struct{}),
	}
	for _, opt := range opts {
		opt(m)
	}
	if m.metrics == nil {
		m.metrics = NewMetrics()
	}

	m.current.Store(&snapshot{
		active:     &gen,
		generation: map[string]*Generation{gen.ID: &gen},
		order:      []*Generation{&gen},
	})
	return m, nil
}

func validateGeneration(gen Generation) error {
	if len(gen.Certificate.Certificate) == 0 {
		return ErrEmptyCertificate
	}
	if gen.ID == "" {
		return errors.New("certsrv: generation id must not be empty")
	}
	return nil
}

func prepareGeneration(gen *Generation) {
	if gen.Certificate.Leaf == nil {
		if leaf, err := x509.ParseCertificate(gen.Certificate.Certificate[0]); err == nil {
			gen.Certificate.Leaf = leaf
		}
	}
	if gen.Leaf == nil {
		gen.Leaf = gen.Certificate.Leaf
	}
}

// Rotate installs cert as the new active generation in a single atomic swap.
// Every previously active generation enters the retiring state and is unloaded
// retireTTL later. Established connections keep using their old generation and
// are never interrupted by the swap.
func (m *Manager) Rotate(gen Generation) error {
	if err := validateGeneration(gen); err != nil {
		return err
	}
	prepareGeneration(&gen)

	start := time.Now()

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopped {
		return ErrManagerStopped
	}

	old := m.current.Load()
	if _, exists := old.generation[gen.ID]; exists {
		return ErrDuplicateGeneration
	}

	now := time.Now()
	retireAt := now.Add(m.retireTTL)

	gens := make(map[string]*Generation, len(old.generation)+1)
	order := make([]*Generation, 0, len(old.order)+1)
	for _, existing := range old.order {
		if existing.ID == old.active.ID && existing.RetireAt.IsZero() {
			retired := *existing
			retired.RetireAt = retireAt
			gens[retired.ID] = &retired
			order = append(order, &retired)
			m.scheduleRetirement(&retired)
		} else {
			gens[existing.ID] = existing
			order = append(order, existing)
		}
	}

	active := gen
	gens[active.ID] = &active
	order = append(order, &active)

	next := &snapshot{
		active:     &active,
		generation: gens,
		order:      order,
	}
	m.current.Store(next)

	m.metrics.rotationCompleted(active.ID, time.Since(start))
	m.metrics.generationActive(active.ID)
	return nil
}

// scheduleRetirement unloads gen after its coexistence window expires. Each
// retiring generation gets its own timer goroutine, which is bounded by the
// number of concurrent generations (normally two).
func (m *Manager) scheduleRetirement(gen *Generation) {
	m.metrics.generationRetiring(gen.ID)
	ttl := time.Until(gen.RetireAt)
	if ttl <= 0 {
		m.retire(gen.ID)
		return
	}
	m.wg.Add(1)
	go func(id string, deadline time.Time) {
		defer m.wg.Done()
		timer := time.NewTimer(time.Until(deadline))
		defer timer.Stop()
		select {
		case <-timer.C:
			m.retire(id)
		case <-m.stopCh:
		}
	}(gen.ID, gen.RetireAt)
}

// retire removes a generation once its coexistence window has elapsed. The
// active generation can never be retired because only superseded generations
// are scheduled.
func (m *Manager) retire(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopped {
		return
	}

	old := m.current.Load()
	_, ok := old.generation[id]
	if !ok || old.active.ID == id {
		return
	}

	gens := make(map[string]*Generation, len(old.generation)-1)
	order := make([]*Generation, 0, len(old.order)-1)
	for _, existing := range old.order {
		if existing.ID != id {
			gens[existing.ID] = existing
			order = append(order, existing)
		}
	}
	m.current.Store(&snapshot{
		active:     old.active,
		generation: gens,
		order:      order,
	})
	m.metrics.generationRetired(id)
}

// GetCertificate is the tls.Config callback. It always returns the single
// active generation, so new handshakes can never negotiate a stale
// certificate, and the switch takes effect on the very next handshake without
// restarting the listener.
func (m *Manager) GetCertificate(_ *tls.ClientHelloInfo) (*tls.Certificate, error) {
	snap := m.current.Load()
	if snap == nil || snap.active == nil {
		return nil, ErrManagerStopped
	}
	return &snap.active.Certificate, nil
}

// ActiveGeneration returns the ID of the generation served on new handshakes.
func (m *Manager) ActiveGeneration() string {
	return m.current.Load().active.ID
}

// GenerationStatus describes one loaded generation for status reporting.
type GenerationStatus struct {
	ID       string
	State    string
	RetireAt time.Time
}

// Status returns every loaded generation, oldest first.
func (m *Manager) Status() []GenerationStatus {
	snap := m.current.Load()
	out := make([]GenerationStatus, 0, len(snap.order))
	for _, gen := range snap.order {
		state := "retiring"
		if gen.ID == snap.active.ID {
			state = "active"
		}
		out = append(out, GenerationStatus{ID: gen.ID, State: state, RetireAt: gen.RetireAt})
	}
	return out
}

// Snapshot returns a point-in-time copy of the loaded generations. It exists
// for tests and diagnostics; the hot path uses GetCertificate instead.
func (m *Manager) Snapshot() []Generation {
	snap := m.current.Load()
	out := make([]Generation, 0, len(snap.order))
	for _, gen := range snap.order {
		out = append(out, *gen)
	}
	return out
}

// Stop cancels pending retirement timers. It does not close TLS connections.
func (m *Manager) Stop() {
	m.mu.Lock()
	if m.stopped {
		m.mu.Unlock()
		return
	}
	m.stopped = true
	close(m.stopCh)
	m.mu.Unlock()
	m.wg.Wait()
}
