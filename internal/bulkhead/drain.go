package bulkhead

import "time"

// drainLoop 负责把延后队列中的任务重新派发给健康 worker。
// 故障上下文的任务因此只会被延后，不会被错误地快速失败，
// 也永远不会再被派发给仍处于故障态的上下文。
func (d *Dispatcher) drainLoop() {
	defer d.wg.Done()
	for {
		select {
		case <-d.drainSig:
		case <-time.After(50 * time.Millisecond):
		case <-d.stop:
			return
		}
		d.drainOnce()
	}
}

func (d *Dispatcher) drainOnce() {
	for {
		select {
		case qt := <-d.deferred.pop():
			if !d.dispatchDeferred(qt) {
				// 暂时没有健康 worker：放回队首，等待下一轮唤醒。
				d.deferred.TryEnqueue(qt)
				return
			}
			d.metrics.deferredDrained.Add(1)
		default:
			return
		}
	}
}

func (d *Dispatcher) dispatchDeferred(qt queuedTask) bool {
	d.mu.RLock()
	defer d.mu.RUnlock()

	w := d.pickWorkerLocked(qt.task.ContextID)
	if w == nil {
		return false
	}
	select {
	case w.tasks <- qt:
		return true
	default:
		return false
	}
}

// Shutdown 优雅停止服务，停止后所有 Submit 返回 ErrServiceStopped。
func (d *Dispatcher) Shutdown() {
	d.stopOnce.Do(func() { close(d.stop) })
	d.wg.Wait()
}

// Metrics 返回指标快照。
func (d *Dispatcher) Metrics() Snapshot { return d.metrics.Snapshot() }

// DeferredLen 返回延后队列当前长度。
func (d *Dispatcher) DeferredLen() int { return d.deferred.len() }

// WorkerState 返回指定上下文的 worker 状态（healthy/faulted/restarted）。
func (d *Dispatcher) WorkerState(contextID int) string {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if contextID < 0 || contextID >= len(d.workers) {
		return "unknown"
	}
	switch d.workers[contextID].loadState() {
	case stateHealthy:
		return "healthy"
	case stateFaulted:
		return "faulted"
	case stateRestarted:
		return "restarted"
	default:
		return "unknown"
	}
}

// HealthyWorkers 返回当前健康 worker 数量。
func (d *Dispatcher) HealthyWorkers() int {
	d.mu.RLock()
	defer d.mu.RUnlock()
	n := 0
	for _, w := range d.workers {
		if w.healthy() {
			n++
		}
	}
	return n
}
