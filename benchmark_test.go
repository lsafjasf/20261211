package certsrv

import (
	"crypto/tls"
	"net"
	"strconv"
	"testing"
	"time"
)

func BenchmarkGetCertificate(b *testing.B) {
	manager, err := NewManager(testGeneration(b, "gen-1"), WithRetireTTL(time.Minute))
	if err != nil {
		b.Fatal(err)
	}
	defer manager.Stop()

	hello := &tls.ClientHelloInfo{ServerName: "localhost"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := manager.GetCertificate(hello); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRotate(b *testing.B) {
	metrics := NewMetrics()
	manager, err := NewManager(testGeneration(b, "bench-0"), WithRetireTTL(time.Hour), WithMetrics(metrics))
	if err != nil {
		b.Fatal(err)
	}
	defer manager.Stop()

	certs := make([]Generation, b.N+1)
	for i := range certs {
		certs[i] = testGeneration(b, "bench-"+strconv.Itoa(i))
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := manager.Rotate(certs[i+1]); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkTLSHandshake(b *testing.B) {
	h := startTestServer(b, time.Minute)
	b.Cleanup(h.stop)

	dialer := &net.Dialer{}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rawConn, err := dialer.Dial("tcp", h.addr)
		if err != nil {
			b.Fatal(err)
		}
		client := tls.Client(rawConn, &tls.Config{InsecureSkipVerify: true})
		if err := client.Handshake(); err != nil {
			b.Fatal(err)
		}
		_ = client.Close()
	}
}
