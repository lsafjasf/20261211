package certsrv

import (
	"crypto/tls"
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

type testHarness struct {
	manager *Manager
	metrics *Metrics
	server  *Server
	addr    string
	stop    func()
}

func startTestServer(t testing.TB, ttl time.Duration) *testHarness {
	t.Helper()
	metrics := NewMetrics()
	manager, err := NewManager(testGeneration(t, "gen-1"), WithRetireTTL(ttl), WithMetrics(metrics))
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	server := NewServer(manager, metrics, EchoHandler)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() { _ = server.Serve(listener) }()

	return &testHarness{
		manager: manager,
		metrics: metrics,
		server:  server,
		addr:    listener.Addr().String(),
		stop: func() {
			_ = listener.Close()
			manager.Stop()
		},
	}
}

func dialTLS(t *testing.T, addr string) (*tls.Conn, time.Duration) {
	t.Helper()
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	rawConn, err := dialer.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	conn := tls.Client(rawConn, &tls.Config{
		InsecureSkipVerify: true,
		MinVersion:         tls.VersionTLS12,
	})
	start := time.Now()
	if err := conn.Handshake(); err != nil {
		_ = rawConn.Close()
		t.Fatalf("handshake: %v", err)
	}
	return conn, time.Since(start)
}

func assertServedGeneration(t *testing.T, conn *tls.Conn, want string) {
	t.Helper()
	leaf := conn.ConnectionState().PeerCertificates[0]
	if err := AssertGeneration(leaf, want); err != nil {
		t.Fatalf("wrong generation served: %v", err)
	}
}

func echoRoundTrip(t *testing.T, conn *tls.Conn, payload string) {
	t.Helper()
	if _, err := conn.Write([]byte(payload)); err != nil {
		t.Fatalf("write: %v", err)
	}
	buf := make([]byte, len(payload))
	if _, err := io.ReadFull(conn, buf); err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(buf) != payload {
		t.Fatalf("echo = %q, want %q", buf, payload)
	}
}

func TestServedGenerationFollowsRotation(t *testing.T) {
	h := startTestServer(t, time.Minute)
	defer h.stop()

	conn, _ := dialTLS(t, h.addr)
	assertServedGeneration(t, conn, "gen-1")
	echoRoundTrip(t, conn, "before-rotation")

	if err := h.manager.Rotate(testGeneration(t, "gen-2")); err != nil {
		t.Fatalf("Rotate: %v", err)
	}

	conn2, _ := dialTLS(t, h.addr)
	assertServedGeneration(t, conn2, "gen-2")
	echoRoundTrip(t, conn2, "after-rotation")

	// The pre-rotation connection stays fully functional on the old generation.
	assertServedGeneration(t, conn, "gen-1")
	echoRoundTrip(t, conn, "still-alive")

	_ = conn.Close()
	_ = conn2.Close()

	snap := h.metrics.Get()
	if snap.HandshakesFail != 0 {
		t.Fatalf("handshake failures = %d, want 0", snap.HandshakesFail)
	}
	if snap.WrongGeneration != 0 {
		t.Fatalf("wrong-generation handshakes = %d, want 0", snap.WrongGeneration)
	}
}

func TestConcurrentDialsDuringRotation(t *testing.T) {
	h := startTestServer(t, time.Minute)
	defer h.stop()

	base, _ := dialTLS(t, h.addr)
	assertServedGeneration(t, base, "gen-1")
	_ = base.Close()

	const workers = 32
	const rounds = 8
	var wg sync.WaitGroup
	var failures atomicCounter
	var wrongGen atomicCounter

	for round := 0; round < rounds; round++ {
		nextID := "gen-" + string(rune('2'+round))
		errCh := make(chan error, 1)
		allowed := map[string]bool{h.manager.ActiveGeneration(): true, nextID: true}

		wg.Add(workers)
		for worker := 0; worker < workers; worker++ {
			go func(allowed map[string]bool) {
				defer wg.Done()
				conn, err := func() (*tls.Conn, error) {
					dialer := &net.Dialer{Timeout: 5 * time.Second}
					rawConn, err := dialer.Dial("tcp", h.addr)
					if err != nil {
						return nil, err
					}
					client := tls.Client(rawConn, &tls.Config{InsecureSkipVerify: true})
					if err := client.Handshake(); err != nil {
						_ = rawConn.Close()
						return nil, err
					}
					return client, nil
				}()
				if err != nil {
					failures.add(1)
					return
				}
				served := GenerationIDFromLeaf(conn.ConnectionState().PeerCertificates[0])
				if !allowed[served] {
					wrongGen.add(1)
				}
				echoRoundTrip(t, conn, "concurrent")
				_ = conn.Close()
			}(allowed)
		}

		if err := h.manager.Rotate(testGeneration(t, nextID)); err != nil {
			errCh <- err
		}
		close(errCh)
		if err := <-errCh; err != nil {
			t.Fatalf("Rotate %s: %v", nextID, err)
		}
		wg.Wait()

		// After the barrier every new handshake must see exactly the new generation.
		probe, _ := dialTLS(t, h.addr)
		assertServedGeneration(t, probe, nextID)
		_ = probe.Close()
	}

	if failures.get() != 0 {
		t.Fatalf("handshake failures during rotation = %d, want 0", failures.get())
	}
	if wrongGen.get() != 0 {
		t.Fatalf("unrecognized generations = %d, want 0", wrongGen.get())
	}

	snap := h.metrics.Get()
	if snap.HandshakesFail != 0 {
		t.Fatalf("server-side handshake failures = %d, want 0", snap.HandshakesFail)
	}
}

type atomicCounter struct {
	mu sync.Mutex
	n  int
}

func (c *atomicCounter) add(delta int) {
	c.mu.Lock()
	c.n += delta
	c.mu.Unlock()
}

func (c *atomicCounter) get() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}
