package handover

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"sync"
	"time"
)

const (
	DefaultDrainGrace   = 2500 * time.Millisecond
	DefaultReadyTimeout = 2 * time.Second
	DefaultAckTimeout   = 2 * time.Second
)

// Event marks a state transition, useful for tests and operational logs.
type Event struct {
	At         time.Time
	Kind       string
	Generation int64
	Detail     string
}

type generation struct {
	id        int64
	cmd       *exec.Cmd
	ctrl      *Conn
	events    chan controlEvent // pump -> waiter; large buffer, single consumer
	closeCh   chan struct{}
	closeOnce sync.Once
	waitErr   error
}

type controlEvent struct {
	msg Msg
	err error
}

// Supervisor owns the single listening socket for its whole lifetime. Worker
// generations receive the descriptor through SCM_RIGHTS and hand it back by
// releasing their duplicate; the kernel keeps the socket alive throughout.
type Supervisor struct {
	addr       string
	serviceMS  int
	listener   net.Listener
	listenFile *os.File
	mu         sync.Mutex
	current    *generation
	nextGen    int64
	events     []Event
	done       chan struct{}
	binPath    string
	drainGrace time.Duration
	readyAfter time.Duration
	ackTimeout time.Duration
	workerBin  string
}

func NewSupervisor(addr string, serviceMS int) (*Supervisor, error) {
	lc := net.ListenConfig{Control: setReuseAddr}
	ln, err := lc.Listen(backgroundCtx(), "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("listen %s: %w", addr, err)
	}
	tcpLn, ok := ln.(*net.TCPListener)
	if !ok {
		_ = ln.Close()
		return nil, fmt.Errorf("unexpected listener type %T", ln)
	}
	file, err := tcpLn.File()
	if err != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("duplicate listener: %w", err)
	}
	bin, err := os.Executable()
	if err != nil {
		_ = file.Close()
		_ = ln.Close()
		return nil, err
	}
	s := &Supervisor{
		addr:       addr,
		serviceMS:  serviceMS,
		listener:   ln,
		listenFile: file,
		done:       make(chan struct{}),
		binPath:    bin,
		drainGrace: DefaultDrainGrace,
		readyAfter: DefaultReadyTimeout,
		ackTimeout: DefaultAckTimeout,
	}
	return s, nil
}

// WithWorkerBinary overrides the executable spawned for each generation,
// mainly so tests can point at a prebuilt worker binary.
func (s *Supervisor) WithWorkerBinary(path string) *Supervisor {
	s.workerBin = path
	return s
}

func (s *Supervisor) Addr() string { return s.listener.Addr().String() }

func (s *Supervisor) record(kind string, gen int64, detail string) {
	s.events = append(s.events, Event{At: time.Now(), Kind: kind, Generation: gen, Detail: detail})
}

func (s *Supervisor) Events() []Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Event, len(s.events))
	copy(out, s.events)
	return out
}

// Start launches the first worker generation and activates it.
func (s *Supervisor) Start() error {
	s.mu.Lock()
	s.nextGen++
	gen := s.nextGen
	s.mu.Unlock()

	g, err := s.spawn(gen)
	if err != nil {
		return err
	}
	if err := s.await(g, MsgReady, s.readyAfter); err != nil {
		s.kill(g)
		return fmt.Errorf("generation %d not ready: %w", gen, err)
	}
	if err := g.ctrl.Send(Msg{Type: MsgActivate, Generation: gen}, s.listenFile); err != nil {
		s.kill(g)
		return fmt.Errorf("activate generation %d: %w", gen, err)
	}
	if err := s.await(g, MsgAccepting, s.ackTimeout); err != nil {
		s.kill(g)
		return fmt.Errorf("generation %d accept confirmation: %w", gen, err)
	}

	s.mu.Lock()
	s.current = g
	s.record("generation_active", gen, "")
	s.mu.Unlock()
	return nil
}
