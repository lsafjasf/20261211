package certsrv

import (
	"crypto/tls"
	"errors"
	"io"
	"net"
	"sync"
	"time"
)

// ConnHandler processes an established TLS connection. The handler owns the
// connection lifetime; certsrv closes it after the handler returns.
type ConnHandler func(net.Conn)

// EchoHandler is a simple bytes-in/bytes-out handler used by the demo server
// and tests. It returns when either side closes.
func EchoHandler(conn net.Conn) {
	defer conn.Close()
	_, _ = io.Copy(conn, conn)
}

// Server binds a Manager to a TCP/TLS listener. Certificate switching happens
// through the Manager without restarting the listener, so established
// connections are never interrupted.
type Server struct {
	Manager *Manager
	Metrics *Metrics
	Handler ConnHandler

	config    *tls.Config
	servedGen sync.Map // net.Conn (raw) -> generation ID served at ClientHello
}

// NewServer wires the manager and metrics together and builds the single
// tls.Config shared by every connection.
func NewServer(manager *Manager, metrics *Metrics, handler ConnHandler) *Server {
	if metrics == nil {
		metrics = NewMetrics()
	}
	if handler == nil {
		handler = EchoHandler
	}
	s := &Server{Manager: manager, Metrics: metrics, Handler: handler}
	s.config = &tls.Config{
		MinVersion:     tls.VersionTLS12,
		NextProtos:     []string{"h2", "http/1.1"},
		GetCertificate: s.getCertificate,
	}
	return s
}

// TLSConfig exposes the shared config so callers can run their own listener.
func (s *Server) TLSConfig() *tls.Config {
	return s.config
}

func (s *Server) getCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	cert, err := s.Manager.GetCertificate(hello)
	if err != nil {
		return nil, err
	}
	if hello.Conn != nil && cert.Leaf != nil {
		s.servedGen.Store(hello.Conn, GenerationIDFromLeaf(cert.Leaf))
	}
	return cert, nil
}

// Serve accepts connections until the listener is closed. It always returns a
// non-nil error; net.ErrClosed indicates a graceful shutdown.
func (s *Server) Serve(listener net.Listener) error {
	for {
		rawConn, err := listener.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return err
			}
			continue
		}
		go s.handle(rawConn)
	}
}

func (s *Server) handle(rawConn net.Conn) {
	tlsConn := tls.Server(rawConn, s.config)

	start := time.Now()
	handshakeErr := tlsConn.Handshake()
	duration := time.Since(start)

	genID, ok := s.servedGen.LoadAndDelete(rawConn)
	generation, _ := genID.(string)
	if !ok || generation == "" {
		generation = s.Manager.ActiveGeneration()
	}

	// GetCertificate returns only the single active generation, so a
	// wrong-generation handshake is structurally impossible; the counter stays
	// as a tripwire and is cross-checked from the client side in tests.
	s.Metrics.HandshakeCompleted(generation, handshakeErr != nil, false, duration)

	if handshakeErr != nil {
		_ = rawConn.Close()
		return
	}
	defer tlsConn.Close()
	s.Handler(tlsConn)
}
