package certsrv

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"runtime"
	"testing"
	"time"
)

func TestHandshakeP99Under120ms(t *testing.T) {
	h := startTestServer(t, time.Minute)
	defer h.stop()

	// Warm up listener, timers and TLS session caches.
	for i := 0; i < 20; i++ {
		conn, _ := dialTLS(t, h.addr)
		_ = conn.Close()
	}

	const samples = 500
	var maxClient time.Duration
	for i := 0; i < samples; i++ {
		conn, clientLatency := dialTLS(t, h.addr)
		if clientLatency > maxClient {
			maxClient = clientLatency
		}
		_ = conn.Close()
	}

	snap := h.metrics.Get()
	if snap.HandshakesFail != 0 {
		t.Fatalf("handshake failures = %d, want 0", snap.HandshakesFail)
	}
	if snap.LatencyCount < samples {
		t.Fatalf("recorded handshakes = %d, want >= %d", snap.LatencyCount, samples)
	}
	if snap.LatencyP99Ms > 120 {
		t.Fatalf("server-side handshake p99 = %g ms, want <= 120 ms", snap.LatencyP99Ms)
	}
	t.Logf("handshake p99=%gms (server histogram), max client observed=%v", snap.LatencyP99Ms, maxClient)
}

func TestSwitchCompletesWithinThreeSeconds(t *testing.T) {
	h := startTestServer(t, time.Minute)
	defer h.stop()

	conn, _ := dialTLS(t, h.addr)
	defer conn.Close()

	for _, id := range []string{"gen-2", "gen-3", "gen-4"} {
		start := time.Now()
		if err := h.manager.Rotate(testGeneration(t, id)); err != nil {
			t.Fatalf("Rotate %s: %v", id, err)
		}
		swapped := time.Since(start)

		probe, _ := dialTLS(t, h.addr)
		assertServedGeneration(t, probe, id)
		_ = probe.Close()

		endToEnd := time.Since(start)
		if endToEnd > 3*time.Second {
			t.Fatalf("switch to %s took %v (swap %v), want <= 3s end-to-end", id, endToEnd, swapped)
		}
		t.Logf("switch to %s: swap=%v end-to-end=%v", id, swapped, endToEnd)
	}

	snap := h.metrics.Get()
	if snap.RotationP99Ms > 120 {
		t.Fatalf("rotation p99 = %g ms, expected sub-second atomic swap", snap.RotationP99Ms)
	}

	// Established connection survives every rotation and keeps its original cert.
	assertServedGeneration(t, conn, "gen-1")
	echoRoundTrip(t, conn, "survived-all-switches")
}

func TestOldGenerationUnloadedAfterTTLWithLiveConnections(t *testing.T) {
	ttl := 200 * time.Millisecond
	h := startTestServer(t, ttl)
	defer h.stop()

	oldConn, _ := dialTLS(t, h.addr)
	assertServedGeneration(t, oldConn, "gen-1")

	if err := h.manager.Rotate(testGeneration(t, "gen-2")); err != nil {
		t.Fatalf("Rotate: %v", err)
	}

	// The connection established before the switch must not be force-closed at
	// any point, including after the old generation unloads.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(h.manager.Status()) == 1 && h.manager.ActiveGeneration() == "gen-2" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := h.metrics.Get().Retirements; got != 1 {
		t.Fatalf("retirements = %d, want 1", got)
	}

	echoRoundTrip(t, oldConn, "after-gen-1-unloaded")
	assertServedGeneration(t, oldConn, "gen-1")
	_ = oldConn.Close()

	probe, _ := dialTLS(t, h.addr)
	assertServedGeneration(t, probe, "gen-2")
	_ = probe.Close()
}

func TestRotationMemoryBudget(t *testing.T) {
	ttl := 150 * time.Millisecond
	h := startTestServer(t, ttl)
	defer h.stop()

	runtime.GC()
	var baseline runtime.MemStats
	runtime.ReadMemStats(&baseline)

	// Two generations coexist at peak: one active plus one retiring.
	for _, id := range []string{"gen-2", "gen-3", "gen-4"} {
		if err := h.manager.Rotate(testGeneration(t, id)); err != nil {
			t.Fatalf("Rotate %s: %v", id, err)
		}
		conn, _ := dialTLS(t, h.addr)
		assertServedGeneration(t, conn, id)
		_ = conn.Close()
		time.Sleep(ttl + 100*time.Millisecond)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && len(h.manager.Status()) > 1 {
		time.Sleep(20 * time.Millisecond)
	}

	runtime.GC()
	var peak runtime.MemStats
	runtime.ReadMemStats(&peak)

	delta := int64(peak.HeapAlloc) - int64(baseline.HeapAlloc)
	const budget = int64(32 * 1024 * 1024)
	if delta > budget {
		t.Fatalf("heap growth from rotation = %d bytes, budget %d", delta, budget)
	}
	t.Logf("heap delta=%d bytes (budget %d)", delta, budget)
}

func TestControlHandlerEndToEnd(t *testing.T) {
	h := startTestServer(t, time.Minute)
	defer h.stop()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("control listen: %v", err)
	}
	control := &http.Server{Handler: ControlHandler(h.manager, h.metrics)}
	go func() { _ = control.Serve(listener) }()
	defer control.Close()
	base := "http://" + listener.Addr().String()

	resp, err := http.Post(base+"/rotate", "application/json",
		bytes.NewBufferString(`{"generationId":"gen-9"}`))
	if err != nil {
		t.Fatalf("POST /rotate: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("rotate status = %d, want 200", resp.StatusCode)
	}
	var rotated map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&rotated); err != nil {
		t.Fatalf("decode rotate response: %v", err)
	}
	resp.Body.Close()
	if rotated["activeGeneration"] != "gen-9" {
		t.Fatalf("active after API rotate = %v", rotated["activeGeneration"])
	}

	probe, _ := dialTLS(t, h.addr)
	assertServedGeneration(t, probe, "gen-9")
	_ = probe.Close()

	statusResp, err := http.Get(base + "/status")
	if err != nil {
		t.Fatalf("GET /status: %v", err)
	}
	if statusResp.StatusCode != http.StatusOK {
		t.Fatalf("status code = %d", statusResp.StatusCode)
	}
	statusResp.Body.Close()

	metricsResp, err := http.Get(base + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	body, _ := io.ReadAll(metricsResp.Body)
	metricsResp.Body.Close()
	text := string(body)
	for _, want := range []string{
		"certsrv_handshakes_total",
		"certsrv_handshake_duration_ms_bucket",
		"certsrv_rotations_total",
		"certsrv_generation_state",
	} {
		if !bytes.Contains(body, []byte(want)) {
			t.Fatalf("metrics output missing %q:\n%s", want, text)
		}
	}

	healthResp, err := http.Get(base + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	if healthResp.StatusCode != http.StatusOK {
		t.Fatalf("healthz = %d", healthResp.StatusCode)
	}
	healthResp.Body.Close()
}
