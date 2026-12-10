package bulkhead

import (
	"time"
)

// Submit 提交一个请求并返回 Future。
// 故障上下文的任务被转入延后队列（允许延后，不扩散错误）；
// 健康上下文始终优先直接路由到健康 worker，队列瞬时满载时做有界定時重试，
// 保证故障上下文的积压不会把背压扩散为健康请求的失败。
func (d *Dispatcher) Submit(task Task) (Future, error) {
	f := newFuture()
	qt := queuedTask{task: task, future: f}

	d.mu.RLock()
	select {
	case <-d.stop:
		d.mu.RUnlock()
		d.metrics.rejected.Add(1)
		return Future{}, ErrServiceStopped
	default:
	}
	d.metrics.submitted.Add(1)

	w := d.pickWorkerLocked(task.ContextID)
	if w == nil {
		d.mu.RUnlock()
		// 无可用健康 worker（极端情况）：进入延后队列，等待排空而非快速失败。
		d.enqueueWithRetry(qt)
		return f, nil
	}

	select {
	case w.tasks <- qt:
		d.mu.RUnlock()
	default:
		d.mu.RUnlock()
		// 选中 worker 的局部队列已满：延后处理，绝不溢出到其他上下文的快速路径。
		d.enqueueWithRetry(qt)
	}
	return f, nil
}

// enqueueWithRetry 阻塞入队，直到队列有空位或服务停止。
// 故障任务因此只会被延后，不会把背压失败扩散给健康请求。
func (d *Dispatcher) enqueueWithRetry(qt queuedTask) {
	if d.deferred.Enqueue(qt, d.stop) {
		d.metrics.deferred.Add(1)
		d.signalDrain()
		return
	}
	d.metrics.rejected.Add(1)
	qt.future.resolve(Result{Err: ErrServiceStopped})
}

// pickWorkerLocked 优先选择上下文亲和的健康 worker，否则轮询任意健康 worker。
func (d *Dispatcher) pickWorkerLocked(contextID int) *worker {
	if contextID >= 0 && contextID < len(d.workers) {
		if w := d.workers[contextID]; w.healthy() {
			return w
		}
	}
	n := len(d.workers)
	start := int(d.rr.Load())
	for i := 0; i < n; i++ {
		idx := (start + i) % n
		if d.workers[idx].healthy() {
			d.rr.Store(int32((idx + 1) % n))
			return d.workers[idx]
		}
	}
	return nil
}

func (d *Dispatcher) signalDrain() {
	select {
	case d.drainSig <- struct{}{}:
	default:
	}
}

// fenceLoop 串行处理致命错误上报，保证围栏状态切换无竞态。
func (d *Dispatcher) fenceLoop() {
	defer d.wg.Done()
	for {
		select {
		case sig := <-d.fatalCh:
			d.fence(sig.contextID)
		case <-d.stop:
			return
		}
	}
}

// fence 将指定上下文切换为故障态并隔离其残留任务。
func (d *Dispatcher) fence(contextID int) {
	d.mu.Lock()
	w := d.workers[contextID]
	if !w.healthy() {
		d.mu.Unlock()
		return
	}
	w.state.Store(stateFaulted)
	close(w.tasks) // 通知旧 worker 退出；残留任务由其自身回队到延后队列。
	d.mu.Unlock()
	d.metrics.fences.Add(1)
	d.signalDrain()
	if d.cfg.OnFence != nil {
		d.cfg.OnFence(contextID, time.Now())
	}

	d.wg.Add(1)
	go d.superviseRestart(contextID)
}

// superviseRestart 冷却后用全新的通道和 goroutine 替换故障 worker。
func (d *Dispatcher) superviseRestart(contextID int) {
	defer d.wg.Done()
	select {
	case <-time.After(d.cfg.RestartDelay):
	case <-d.stop:
		return
	}

	fresh := newWorker(contextID, d.cfg.WorkerQueueDepth)
	fresh.state.Store(stateRestarted)

	d.mu.Lock()
	d.workers[contextID] = fresh
	d.mu.Unlock()

	d.runWorker(fresh)
	d.signalDrain()
}
