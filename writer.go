package walcap

import (
	"context"
	"fmt"
	"time"
)

const writerMaxBatchRecords = 4096

func (w *WAL) runWriter() {
	defer close(w.writerDone)
	for {
		w.mu.Lock()
		for len(w.reqs) == 0 && !w.closing {
			w.cond.Wait()
		}
		if w.crashed {
			batch := w.reqs
			w.reqs = nil
			w.failRequests(batch, ErrClosed)
			active := w.active
			w.mu.Unlock()
			if active != nil && active.file != nil {
				_ = active.file.Close()
			}
			return
		}
		if len(w.reqs) == 0 {
			w.mu.Unlock()
			if err := w.sealActive(); err != nil {
				w.mu.Lock()
				if w.fatal == nil {
					w.fatal = err
				}
				w.mu.Unlock()
			}
			return
		}
		batch := w.takeBatch()
		now := time.Now()
		for _, req := range batch {
			if waited := now.Sub(req.startedAt); waited > w.maxQueueWait {
				w.maxQueueWait = waited
			}
		}
		w.mu.Unlock()

		written, growth, err := w.writeBatch(batch)

		w.mu.Lock()
		if err == nil {
			w.committed += written
			w.pending -= written
			w.physical += growth
			if len(batch) > 0 {
				w.durableSeq = batch[len(batch)-1].seq
			}
			now := time.Now()
			for _, req := range batch {
				if latency := now.Sub(req.startedAt); latency > w.maxAppendLatency {
					w.maxAppendLatency = latency
				}
				req.done <- nil
			}
		} else {
			var batchBytes int64
			for _, req := range batch {
				batchBytes += int64(len(req.frame))
			}
			w.pending -= batchBytes
			w.admitted -= batchBytes
			if w.fatal == nil {
				w.fatal = err
			}
			for _, req := range batch {
				req.done <- err
			}
		}
		w.signalSpace()
		w.mu.Unlock()
	}
}

func (w *WAL) takeBatch() []*writeReq {
	count := 0
	bytes := 0
	for count < len(w.reqs) && count < writerMaxBatchRecords {
		frameBytes := len(w.reqs[count].frame)
		if count > 0 && bytes+frameBytes > int(w.opts.CommitBatchBytes) {
			break
		}
		bytes += frameBytes
		count++
	}
	batch := append([]*writeReq(nil), w.reqs[:count]...)
	w.reqs = w.reqs[count:]
	if len(w.reqs) == 0 {
		w.reqs = nil
	}
	return batch
}

func (w *WAL) failRequests(batch []*writeReq, cause error) {
	for _, req := range batch {
		frameLen := int64(len(req.frame))
		w.pending -= frameLen
		w.admitted -= frameLen
		req.done <- cause
	}
}

func (w *WAL) writeBatch(batch []*writeReq) (int64, int64, error) {
	var written int64
	var growth int64
	for _, req := range batch {
		if w.active == nil {
			if err := w.rotateSegment(); err != nil {
				return written, growth, err
			}
			growth += segmentHeaderSize
		}
		frameLen := int64(len(req.frame))
		if w.active.records > 0 &&
			w.active.offset+frameLen > w.opts.SegmentBytes {
			if err := w.sealActive(); err != nil {
				return written, growth, err
			}
			growth += segmentFooterSize
			if err := w.rotateSegment(); err != nil {
				return written, growth, err
			}
			growth += segmentHeaderSize
		}
		if _, err := w.active.file.WriteAt(req.frame, w.active.offset); err != nil {
			return written, growth, fmt.Errorf("walcap: write segment %d: %w",
				w.active.id, err)
		}
		w.active.offset += frameLen
		w.active.records++
		written += frameLen
		growth += frameLen
	}
	if w.active != nil && w.active.file != nil {
		if err := w.active.file.Sync(); err != nil {
			return written, growth, fmt.Errorf("walcap: sync segment %d: %w",
				w.active.id, err)
		}
	}
	return written, growth, nil
}

func (w *WAL) rotateSegment() error {
	active, err := createSegment(w.opts.Dir, w.nextSegID)
	if err != nil {
		return err
	}
	w.nextSegID++
	w.active = active
	w.mu.Lock()
	w.segments = append(w.segments, active)
	w.mu.Unlock()
	return nil
}

func (w *WAL) sealActive() error {
	if w.active == nil || w.active.file == nil {
		return nil
	}
	active := w.active
	dataLen := active.offset - segmentHeaderSize
	footer := encodeSegmentFooter(dataLen, active.records)
	if _, err := active.file.WriteAt(footer, active.offset); err != nil {
		return fmt.Errorf("walcap: write footer %d: %w", active.id, err)
	}
	if err := active.file.Sync(); err != nil {
		return fmt.Errorf("walcap: sync footer %d: %w", active.id, err)
	}
	if err := active.file.Close(); err != nil {
		return fmt.Errorf("walcap: close segment %d: %w", active.id, err)
	}
	active.file = nil
	w.active = nil
	w.mu.Lock()
	w.physical += segmentFooterSize
	w.mu.Unlock()
	return nil
}

func (w *WAL) enqueue(ctx context.Context, payload []byte, frameLen int64,
	startedAt time.Time) (*writeReq, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var deadline time.Time
	if w.opts.MaxQueueWait > 0 {
		deadline = time.Now().Add(w.opts.MaxQueueWait)
	}
	for {
		w.mu.Lock()
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			w.mu.Unlock()
			return nil, fmt.Errorf("%w after %s", ErrCapacityTimeout,
				w.opts.MaxQueueWait)
		}
		stateErr := w.stateError()
		if stateErr != nil {
			w.mu.Unlock()
			return nil, stateErr
		}
		if w.admitted+frameLen <= w.capacity {
			seq := w.nextSeq
			frame, err := encodeRecord(seq, payload)
			if err != nil {
				w.mu.Unlock()
				return nil, err
			}
			w.nextSeq++
			w.admitted += frameLen
			req := &writeReq{
				seq:       seq,
				frame:     frame,
				startedAt: startedAt,
				done:      make(chan error, 1),
			}
			w.reqs = append(w.reqs, req)
			w.pending += frameLen
			w.cond.Signal()
			w.mu.Unlock()
			return req, nil
		}
		if w.opts.MaxCapacityBytes > 0 && w.capacity >= w.opts.MaxCapacityBytes {
			admitted, capacity := w.admitted, w.capacity
			w.mu.Unlock()
			return nil, fmt.Errorf("%w: %d/%d", ErrCapacityExceeded,
				admitted, capacity)
		}
		needAuto := w.opts.AutoExpand && !w.autoExpanding
		if needAuto {
			w.autoExpanding = true
		}
		notify := w.spaceNotify
		w.mu.Unlock()

		if needAuto {
			step := w.opts.ExpandStepBytes
			if step < frameLen {
				step = frameLen
			}
			if _, err := w.expand(step); err != nil {
				w.mu.Lock()
				w.autoExpanding = false
				w.signalSpace()
				w.mu.Unlock()
				return nil, err
			}
			w.mu.Lock()
			w.autoExpanding = false
			w.signalSpace()
			w.mu.Unlock()
			continue
		}
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			return nil, fmt.Errorf("%w after %s", ErrCapacityTimeout,
				w.opts.MaxQueueWait)
		}
		var timeout <-chan time.Time
		var timer *time.Timer
		if !deadline.IsZero() {
			timer = time.NewTimer(time.Until(deadline))
			timeout = timer.C
		}
		select {
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return nil, ctx.Err()
		case <-notify:
			if timer != nil {
				timer.Stop()
			}
		case <-timeout:
			return nil, fmt.Errorf("%w after %s", ErrCapacityTimeout,
				w.opts.MaxQueueWait)
		}
	}
}

func (w *WAL) stateError() error {
	if w.fatal != nil {
		return w.fatal
	}
	if w.closing || w.closed {
		return ErrClosed
	}
	return nil
}

func (w *WAL) signalSpace() {
	close(w.spaceNotify)
	w.spaceNotify = make(chan struct{})
}

// Append assigns a sequence, queues the frame for group commit, and returns
// only after fsync made it durable. The context only bounds capacity waiting;
// once queued, cancellation cannot discard an in-flight write.
func (w *WAL) Append(ctx context.Context, payload []byte) (uint64, error) {
	if int64(len(payload)) > w.opts.MaxRecordBytes {
		return 0, fmt.Errorf("%w: %d > %d", ErrRecordTooLarge,
			len(payload), w.opts.MaxRecordBytes)
	}
	startedAt := time.Now()
	frameLen := int64(recordHeaderSize + len(payload))
	req, err := w.enqueue(ctx, payload, frameLen, startedAt)
	if err != nil {
		return 0, err
	}
	err = <-req.done
	if err != nil {
		return req.seq, err
	}
	return req.seq, nil
}

// Close drains accepted requests, seals the final segment, and stops the
// writer. It is safe to call while other goroutines are appending.
func (w *WAL) Close() error {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil
	}
	w.closing = true
	w.cond.Broadcast()
	w.signalSpace()
	w.mu.Unlock()
	<-w.writerDone
	w.mu.Lock()
	w.closed = true
	err := w.fatal
	w.mu.Unlock()
	return err
}

// Crash stops the writer without sealing the active segment. Use it in tests
// or simulations after acknowledged appends; unacknowledged requests fail.
func (w *WAL) Crash() error {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil
	}
	w.crashed = true
	w.closing = true
	w.cond.Broadcast()
	w.signalSpace()
	w.mu.Unlock()
	<-w.writerDone
	w.mu.Lock()
	w.closed = true
	err := w.fatal
	w.mu.Unlock()
	return err
}
