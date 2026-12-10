package certsrv

import (
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"
)

// latencyBucketsMs mirrors Prometheus histogram bucket edges in milliseconds.
// p99 of handshakes is required to stay under 120 ms.
var latencyBucketsMs = []float64{1, 2, 5, 10, 20, 40, 80, 120, 200, 400, 800, 1600}

// Metrics is a lock-free-on-read registry for the SLO counters of the
// certificate service. It has no external dependencies and renders the
// Prometheus text exposition format.
type Metrics struct {
	mu sync.Mutex

	handshakesOK   uint64
	handshakesFail uint64
	wrongGen       uint64

	rotations   uint64
	retirements uint64

	latencyCount uint64
	latencySumMs float64
	latencyBuck  []uint64

	rotationCount uint64
	rotationSumMs float64
	rotationBuck  []uint64

	activeGen string
	genState  map[string]string
}

// NewMetrics creates an empty Metrics registry.
func NewMetrics() *Metrics {
	return &Metrics{
		latencyBuck:  make([]uint64, len(latencyBucketsMs)),
		rotationBuck: make([]uint64, len(latencyBucketsMs)),
		genState:     make(map[string]string),
	}
}

// HandshakeCompleted records the outcome and server-side duration of one TLS
// handshake. generationID is the leaf generation actually served.
func (m *Metrics) HandshakeCompleted(generationID string, failed, wrongGeneration bool, d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case failed:
		m.handshakesFail++
	case wrongGeneration:
		m.wrongGen++
		m.handshakesOK++
	default:
		m.handshakesOK++
	}
	observeMs(&m.latencyCount, &m.latencySumMs, m.latencyBuck, latencyBucketsMs, d)
}

func (m *Metrics) rotationCompleted(id string, d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rotations++
	observeMs(&m.rotationCount, &m.rotationSumMs, m.rotationBuck, latencyBucketsMs, d)
	m.activeGen = id
	m.genState[id] = "active"
}

func (m *Metrics) generationRetiring(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.genState[id] = "retiring"
}

func (m *Metrics) generationRetired(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.retirements++
	delete(m.genState, id)
}

func (m *Metrics) generationActive(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for genID, state := range m.genState {
		if genID != id && state == "active" {
			m.genState[genID] = "retiring"
		}
	}
	m.genState[id] = "active"
}

func observeMs(count *uint64, sum *float64, buckets []uint64, edges []float64, d time.Duration) {
	ms := float64(d) / float64(time.Millisecond)
	*count++
	*sum += ms
	for i, edge := range edges {
		if ms <= edge {
			buckets[i]++
		}
	}
}

// Snapshot is a point-in-time copy of the metrics for assertions and rendering.
type Snapshot struct {
	HandshakesOK    uint64
	HandshakesFail  uint64
	WrongGeneration uint64
	Rotations       uint64
	Retirements     uint64

	LatencyCount  uint64
	LatencySumMs  float64
	LatencyP99Ms  float64
	RotationCount uint64
	RotationSumMs float64
	RotationP99Ms float64

	ActiveGeneration string
	Generations      map[string]string

	LatencyBuckets  []uint64
	RotationBuckets []uint64
}

// Get returns a consistent Snapshot including p99 estimates from the
// histogram buckets (the upper edge of the bucket containing the quantile).
func (m *Metrics) Get() Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()

	gens := make(map[string]string, len(m.genState))
	for id, state := range m.genState {
		gens[id] = state
	}
	return Snapshot{
		HandshakesOK:     m.handshakesOK,
		HandshakesFail:   m.handshakesFail,
		WrongGeneration:  m.wrongGen,
		Rotations:        m.rotations,
		Retirements:      m.retirements,
		LatencyCount:     m.latencyCount,
		LatencySumMs:     m.latencySumMs,
		LatencyP99Ms:     quantileMs(0.99, m.latencyBuck, m.latencyCount, latencyBucketsMs),
		RotationCount:    m.rotationCount,
		RotationSumMs:    m.rotationSumMs,
		RotationP99Ms:    quantileMs(0.99, m.rotationBuck, m.rotationCount, latencyBucketsMs),
		ActiveGeneration: m.activeGen,
		Generations:      gens,
		LatencyBuckets:   append([]uint64(nil), m.latencyBuck...),
		RotationBuckets:  append([]uint64(nil), m.rotationBuck...),
	}
}

func quantileMs(q float64, buckets []uint64, count uint64, edges []float64) float64 {
	if count == 0 {
		return 0
	}
	target := uint64(float64(count)*q + 0.5)
	var cumulative uint64
	for i, bucketCount := range buckets {
		cumulative += bucketCount
		if cumulative >= target {
			return edges[i]
		}
	}
	return edges[len(edges)-1]
}

// WritePrometheus renders the Prometheus text exposition format.
func (m *Metrics) WritePrometheus(w io.Writer) {
	snap := m.Get()

	fmt.Fprintf(w, "# HELP certsrv_handshakes_total TLS handshakes by outcome.\n")
	fmt.Fprintf(w, "# TYPE certsrv_handshakes_total counter\n")
	fmt.Fprintf(w, "certsrv_handshakes_total{result=\"success\"} %d\n", snap.HandshakesOK)
	fmt.Fprintf(w, "certsrv_handshakes_total{result=\"failure\"} %d\n", snap.HandshakesFail)
	fmt.Fprintf(w, "certsrv_handshakes_total{result=\"wrong_generation\"} %d\n", snap.WrongGeneration)

	writeHistogram(w, "certsrv_handshake_duration_ms",
		"TLS handshake duration in milliseconds.",
		snap.LatencyCount, snap.LatencySumMs, snap.LatencyBuckets, latencyBucketsMs)
	writeHistogram(w, "certsrv_rotation_duration_ms",
		"Certificate generation switch duration in milliseconds.",
		snap.RotationCount, snap.RotationSumMs, snap.RotationBuckets, latencyBucketsMs)

	fmt.Fprintf(w, "# HELP certsrv_rotations_total Certificate generations installed.\n")
	fmt.Fprintf(w, "# TYPE certsrv_rotations_total counter\n")
	fmt.Fprintf(w, "certsrv_rotations_total %d\n", snap.Rotations)
	fmt.Fprintf(w, "# HELP certsrv_retirements_total Certificate generations unloaded after the coexistence window.\n")
	fmt.Fprintf(w, "# TYPE certsrv_retirements_total counter\n")
	fmt.Fprintf(w, "certsrv_retirements_total %d\n", snap.Retirements)

	ids := make([]string, 0, len(snap.Generations))
	for id := range snap.Generations {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	fmt.Fprintf(w, "# HELP certsrv_generation_state Loaded certificate generation state (1 active, 2 retiring, 0 unloaded).\n")
	fmt.Fprintf(w, "# TYPE certsrv_generation_state gauge\n")
	for _, id := range ids {
		value := 2
		if snap.Generations[id] == "active" {
			value = 1
		}
		fmt.Fprintf(w, "certsrv_generation_state{generation=%q} %d\n", id, value)
	}
}

func writeHistogram(w io.Writer, name, help string, count uint64, sumMs float64, buckets []uint64, edges []float64) {
	fmt.Fprintf(w, "# HELP %s %s\n", name, strings.ReplaceAll(help, "\n", " "))
	fmt.Fprintf(w, "# TYPE %s histogram\n", name)
	for i, edge := range edges {
		fmt.Fprintf(w, "%s_bucket{le=\"%g\"} %d\n", name, edge, buckets[i])
	}
	fmt.Fprintf(w, "%s_bucket{le=\"+Inf\"} %d\n", name, count)
	fmt.Fprintf(w, "%s_sum %g\n", name, sumMs)
	fmt.Fprintf(w, "%s_count %d\n", name, count)
}
