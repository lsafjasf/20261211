package walfence

import (
	"bytes"
	"fmt"
	"time"
)

func (s *Store) runCommitter() {
	defer close(s.doneCh)

	var batch []*commitCall
	var timer *time.Timer
	var timerC <-chan time.Time

	stopTimer := func() {
		if timer == nil {
			return
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer = nil
		timerC = nil
	}
	flush := func() {
		if len(batch) == 0 {
			return
		}
		calls := batch
		batch = nil
		stopTimer()
		s.flushBatch(calls)
	}

	for {
		select {
		case call := <-s.commitCh:
			if len(batch) == 0 {
				timer = time.NewTimer(s.cfg.BatchWait)
				timerC = timer.C
			}
			batch = append(batch, call)
			if len(batch) >= s.cfg.MaxBatch {
				flush()
			}
		case <-timerC:
			flush()
		case fence := <-s.fenceCh:
			flush()
			s.handleFence(fence)
		case shutdown := <-s.shutdownCh:
			for {
				select {
				case call := <-s.commitCh:
					batch = append(batch, call)
				default:
					flush()
					if err := s.file.Sync(); err != nil {
						_ = s.file.Close()
						shutdown.res <- struct{}{}
						return
					}
					if err := s.file.Close(); err != nil {
						shutdown.res <- struct{}{}
						return
					}
					shutdown.res <- struct{}{}
					return
				}
			}
		}
	}
}

func (s *Store) flushBatch(calls []*commitCall) {
	valid := make([]*commitCall, 0, len(calls))
	frames := make([][]byte, 0, len(calls))

	currentGeneration := s.Generation()
	for _, call := range calls {
		if call.token.Generation != currentGeneration {
			s.metrics.RejectedStale.Add(1)
			s.completeCall(call, Ack{}, ErrStaleGeneration)
			continue
		}
		lsn := s.nextLSN
		s.nextLSN++
		call.lsn = lsn
		frame, err := encodeFrame(Frame{
			Type:       recordData,
			Generation: call.token.Generation,
			LSN:        lsn,
			WriterID:   call.token.WriterID,
			Key:        call.key,
			Payload:    call.payload,
		})
		if err != nil {
			s.completeCall(call, Ack{}, err)
			continue
		}
		valid = append(valid, call)
		frames = append(frames, frame)
	}

	if len(frames) == 0 {
		return
	}

	var raw bytes.Buffer
	for _, frame := range frames {
		raw.Write(frame)
	}
	if _, err := s.file.Write(raw.Bytes()); err != nil {
		for _, call := range valid {
			s.completeCall(call, Ack{}, fmt.Errorf("append WAL batch: %w", err))
		}
		return
	}
	if err := s.file.Sync(); err != nil {
		for _, call := range valid {
			s.completeCall(call, Ack{}, fmt.Errorf("fsync WAL batch: %w", err))
		}
		return
	}

	s.metrics.Committed.Add(uint64(len(valid)))
	s.metrics.BytesWritten.Add(uint64(raw.Len()))
	for _, call := range valid {
		ack := Ack{
			LSN:        call.lsn,
			Generation: call.token.Generation,
			WriterID:   call.token.WriterID,
			Key:        call.key,
		}
		s.completeCall(call, ack, nil)
	}
}

func (s *Store) handleFence(fence *fenceCall) {
	lsn := s.nextLSN
	s.nextLSN++
	reason := fence.reason
	if len(reason) > maxKeyLen {
		reason = reason[:maxKeyLen]
	}
	frame, err := encodeFrame(Frame{
		Type:       recordFence,
		Generation: fence.newGen,
		LSN:        lsn,
		WriterID:   "system",
		Key:        reason,
	})
	if err != nil {
		fence.res <- FenceResult{
			OldGeneration: fence.oldGen,
			NewGeneration: fence.newGen,
			StartedAt:     fence.startedAt,
			EffectiveAt:   time.Now(),
			Err:           err,
		}
		return
	}
	if _, err := s.file.Write(frame); err != nil {
		fence.res <- FenceResult{OldGeneration: fence.oldGen, NewGeneration: fence.newGen, StartedAt: fence.startedAt, EffectiveAt: time.Now(), Err: err}
		return
	}
	if err := s.file.Sync(); err != nil {
		fence.res <- FenceResult{OldGeneration: fence.oldGen, NewGeneration: fence.newGen, StartedAt: fence.startedAt, EffectiveAt: time.Now(), Err: err}
		return
	}

	metaErr := writeGenerationMetadata(s.cfg.Dir, generationMetadata{
		Version:           1,
		CurrentGeneration: fence.newGen,
		BoundaryLSN:       lsn,
		Reason:            reason,
		UpdatedAt:         time.Now().UTC(),
	})

	s.stateMu.Lock()
	s.generation = fence.newGen
	s.phase = phaseActive
	s.fenceBoundary = lsn
	s.stateMu.Unlock()
	s.metrics.Fences.Add(1)

	effective := time.Now()
	result := FenceResult{
		OldGeneration:  fence.oldGen,
		NewGeneration:  fence.newGen,
		BoundaryLSN:    lsn,
		StartedAt:      fence.startedAt,
		EffectiveAt:    effective,
		RejectWindowMS: float64(effective.Sub(fence.startedAt).Microseconds()) / 1000.0,
		FenceLatencyMS: float64(effective.Sub(fence.startedAt).Microseconds()) / 1000.0,
	}
	if metaErr != nil {
		result.MetadataError = metaErr.Error()
	}
	fence.res <- result
}
