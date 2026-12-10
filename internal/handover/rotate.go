package handover

import (
	"fmt"
	"time"
)

// RotationReport captures the measured handover window.
type RotationReport struct {
	OldGeneration int64
	NewGeneration int64
	SwitchMS      int64 // new gen accepting minus rotation start
	DrainMS       int64 // old gen from standdown to fully drained
	TotalMS       int64
}

// Rotate performs an online handover: a new generation is started and
// activated before the old one stops accepting, so the kernel listen queue
// absorbs every incoming connection during the overlap.
func (s *Supervisor) Rotate() (RotationReport, error) {
	start := time.Now()

	s.mu.Lock()
	old := s.current
	s.nextGen++
	newID := s.nextGen
	s.mu.Unlock()
	if old == nil {
		return RotationReport{}, fmt.Errorf("supervisor not started")
	}

	next, err := s.spawn(newID)
	if err != nil {
		return RotationReport{}, err
	}
	if err := s.await(next, MsgReady, s.readyAfter); err != nil {
		s.kill(next)
		return RotationReport{}, fmt.Errorf("generation %d not ready: %w", newID, err)
	}

	// Both generations briefly reference the same listening socket. Exactly
	// one Accept call wins per queued connection, so work is never duplicated.
	if err := next.ctrl.Send(Msg{Type: MsgActivate, Generation: newID}, s.listenFile); err != nil {
		s.kill(next)
		return RotationReport{}, fmt.Errorf("activate generation %d: %w", newID, err)
	}
	if err := s.await(next, MsgAccepting, s.ackTimeout); err != nil {
		s.kill(next)
		return RotationReport{}, fmt.Errorf("generation %d accept confirmation: %w", newID, err)
	}
	switchMS := time.Since(start).Milliseconds()

	s.mu.Lock()
	s.current = next
	s.record("generation_active", newID, "")
	s.mu.Unlock()

	// The old generation stops accepting only after the successor is live.
	if err := old.ctrl.Send(Msg{
		Type:       MsgStanddown,
		Generation: old.id,
		GraceMS:    int(s.drainGrace / time.Millisecond),
	}); err != nil {
		s.kill(old)
		return RotationReport{}, fmt.Errorf("standdown generation %d: %w", old.id, err)
	}

	drained, err := s.awaitDrained(old)
	report := RotationReport{
		OldGeneration: old.id,
		NewGeneration: newID,
		SwitchMS:      switchMS,
		DrainMS:       drained,
		TotalMS:       time.Since(start).Milliseconds(),
	}
	return report, err
}

func (s *Supervisor) awaitDrained(g *generation) (int64, error) {
	wait := s.drainGrace + s.ackTimeout
	deadline := time.After(wait)
	for {
		select {
		case ev := <-g.events:
			if ev.err != nil {
				return 0, ev.err
			}
			if ev.msg.Type == MsgDrained {
				_ = g.ctrl.Close()
				g.closeOnce.Do(func() { close(g.closeCh) })
				if ev.msg.Inflight != 0 {
					return ev.msg.DrainMS, fmt.Errorf("generation %d exited with %d in-flight", g.id, ev.msg.Inflight)
				}
				return ev.msg.DrainMS, nil
			}
		case <-deadline:
			s.kill(g)
			return 0, fmt.Errorf("generation %d did not drain within %s", g.id, wait)
		}
	}
}

// Close asks the active generation to drain, then releases the listener.
func (s *Supervisor) Close() error {
	s.mu.Lock()
	active := s.current
	s.mu.Unlock()

	var firstErr error
	if active != nil {
		if err := active.ctrl.Send(Msg{
			Type:       MsgStanddown,
			Generation: active.id,
			GraceMS:    int(s.drainGrace / time.Millisecond),
		}); err != nil {
			firstErr = err
		} else if _, err := s.awaitDrained(active); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if err := s.listenFile.Close(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := s.listener.Close(); err != nil && firstErr == nil {
		firstErr = err
	}
	close(s.done)
	return firstErr
}
