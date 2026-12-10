package handover

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"
)

func backgroundCtx() context.Context { return context.Background() }

func setReuseAddr(network, address string, raw syscall.RawConn) error {
	var setErr error
	err := raw.Control(func(fd uintptr) {
		setErr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1)
	})
	if err != nil {
		return err
	}
	return setErr
}

// spawn starts a worker process. The child-side control socket is forced to
// descriptor 3 so stdio remains available for logs.
func (s *Supervisor) spawn(id int64) (*generation, error) {
	parent, childFile, err := SocketPair()
	if err != nil {
		return nil, err
	}

	bin := s.binPath
	if s.workerBin != "" {
		bin = s.workerBin
	}
	cmd := exec.Command(bin, "worker",
		"-gen", strconv.FormatInt(id, 10),
		"-control-fd", "3",
		"-service-ms", strconv.Itoa(s.serviceMS),
	)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.ExtraFiles = []*os.File{childFile}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	if err := cmd.Start(); err != nil {
		_ = parent.Close()
		_ = childFile.Close()
		return nil, fmt.Errorf("start generation %d: %w", id, err)
	}
	// The child received a dup at descriptor 3; release the parent-side copy
	// of the child endpoint. childFile is its only owner, so this is one close.
	_ = childFile.Close()

	g := &generation{
		id:   id,
		cmd:  cmd,
		ctrl: parent,
		// Generous buffer: a pump must never block and stall the control
		// socket while a rotation waits on a later event.
		events:  make(chan controlEvent, 64),
		closeCh: make(chan struct{}),
	}
	go s.pump(g)
	go func() { g.waitErr = cmd.Wait() }()

	s.mu.Lock()
	s.record("generation_spawned", id, "")
	s.mu.Unlock()
	return g, nil
}

func (s *Supervisor) pump(g *generation) {
	for {
		msg, _, err := g.ctrl.Recv()
		if err != nil {
			select {
			case g.events <- controlEvent{err: err}:
			case <-g.closeCh:
			}
			return
		}
		select {
		case g.events <- controlEvent{msg: msg, err: err}:
		case <-g.closeCh:
			return
		}
	}
}

func (s *Supervisor) await(g *generation, want string, timeout time.Duration) error {
	select {
	case ev := <-g.events:
		if ev.err != nil {
			return ev.err
		}
		if ev.msg.Type != want {
			return fmt.Errorf("want %q, got %q", want, ev.msg.Type)
		}
		return nil
	case <-time.After(timeout):
		return fmt.Errorf("timeout waiting for %q from generation %d", want, g.id)
	}
}

func (s *Supervisor) kill(g *generation) {
	if g.cmd.Process != nil {
		_ = syscall.Kill(-g.cmd.Process.Pid, syscall.SIGKILL)
	}
	_ = g.ctrl.Close()
	g.closeOnce.Do(func() { close(g.closeCh) })
}
