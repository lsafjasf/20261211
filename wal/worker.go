package wal

import (
	"io"
	"time"
)

func (w *WAL) run() {
	defer w.wg.Done()

	var pendingRequests []*Request
	var pendingBytes int64
	lastCommit := time.Now()
	commitTimer := time.NewTimer(time.Hour)
	drainTimer(commitTimer)
	defer commitTimer.Stop()

	flush := func() error {
		if w.cfg.Sync {
			if err := w.file.Sync(); err != nil {
				return err
			}
		}
		for _, request := range pendingRequests {
			w.recordCompletion(request)
			request.notify(nil)
		}
		pendingRequests = pendingRequests[:0]
		pendingBytes = 0
		lastCommit = time.Now()
		return nil
	}

	abort := func(err error) {
		w.admissionMu.Lock()
		w.closing = true
		w.admissionMu.Unlock()

		for _, request := range pendingRequests {
			request.notify(err)
		}
		w.sched.FailAll(err)
		w.setWorkerError(err)
		w.closeOnce.Do(func() { close(w.closed) })
	}

	for {
		chunk := w.sched.Next()
		if chunk == nil {
			closing := w.isClosing()
			byteDue := pendingBytes >= int64(w.cfg.SyncBytes)
			timeDue := time.Since(lastCommit) >= w.cfg.SyncInterval

			if len(pendingRequests) > 0 && (closing || byteDue || timeDue) {
				if err := flush(); err != nil {
					abort(err)
					return
				}
				continue
			}
			if closing {
				return
			}

			if len(pendingRequests) > 0 {
				wait := w.cfg.SyncInterval - time.Since(lastCommit)
				if wait < 0 {
					wait = 0
				}
				commitTimer.Reset(wait)
				select {
				case <-w.wake:
					drainTimer(commitTimer)
				case <-commitTimer.C:
				case <-w.closed:
					drainTimer(commitTimer)
				}
			} else {
				select {
				case <-w.wake:
				case <-w.closed:
				}
			}
			continue
		}

		n, err := w.file.Write(chunk.Frame)
		if err != nil {
			abort(err)
			return
		}
		if n != len(chunk.Frame) {
			abort(io.ErrShortWrite)
			return
		}
		w.sched.Finish(chunk)
		w.bytesWritten.Add(int64(n))
		pendingBytes += int64(n)

		request := chunk.Request
		request.writtenChunks++
		if request.allChunksWritten() {
			pendingRequests = append(pendingRequests, request)
		}

		byteDue := pendingBytes >= int64(w.cfg.SyncBytes)
		timeDue := time.Since(lastCommit) >= w.cfg.SyncInterval
		drainDue := w.sched.Len() == 0 && len(pendingRequests) > 0
		if byteDue || timeDue || drainDue || w.isClosing() {
			if err := flush(); err != nil {
				abort(err)
				return
			}
		}
	}
}

func drainTimer(timer *time.Timer) {
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
}
