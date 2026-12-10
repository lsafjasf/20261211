package bulkhead

import (
	"fmt"
	"sync/atomic"
)

// worker 状态。状态只由调度器在持锁路径下切换，
// worker 自身通过原子读判断是否已被围栏。
const (
	stateHealthy = iota
	stateFaulted
	stateRestarted
)

// fatalSignal 在 worker 捕获到不可恢复上下文错误时上报调度器。
type fatalSignal struct {
	contextID int
	err       *FatalContextError
}

type worker struct {
	id    int
	state atomic.Int32
	tasks chan queuedTask
}

func newWorker(id, queueDepth int) *worker {
	w := &worker{
		id:    id,
		tasks: make(chan queuedTask, queueDepth),
	}
	w.state.Store(stateHealthy)
	return w
}

func (w *worker) loadState() int32 { return w.state.Load() }

func (w *worker) healthy() bool {
	s := w.loadState()
	return s == stateHealthy || s == stateRestarted
}

// run 是 worker 的主循环。任何 panic 都在 goroutine 内部 recover，
// 保证单个上下文的故障不会扩散到其他 worker 或整个进程。
// requeue 负责把故障态下取到的残留任务送回延后队列。
func (w *worker) run(fatal chan<- fatalSignal, metrics *Metrics, stop <-chan struct{}, requeue func(queuedTask)) {
	for {
		select {
		case qt, ok := <-w.tasks:
			if !ok {
				return
			}
			if !w.healthy() {
				requeue(qt)
				continue
			}
			w.execute(qt, fatal, metrics, stop)
		case <-stop:
			return
		}
	}
}

func (w *worker) execute(qt queuedTask, fatal chan<- fatalSignal, metrics *Metrics, stop <-chan struct{}) {
	defer func() {
		if r := recover(); r != nil {
			if fc, ok := r.(*FatalContextError); ok {
				// 不可恢复的上下文错误：上报围栏，当前请求按失败结算。
				metrics.fatalPanics.Add(1)
				metrics.completedFail.Add(1)
				qt.future.resolve(Result{Err: fc})
				select {
				case fatal <- fatalSignal{contextID: w.id, err: fc}:
				case <-stop:
				}
				return
			}
			// 普通业务 panic：隔离在本请求内，不触发上下文围栏。
			metrics.completedFail.Add(1)
			qt.future.resolve(Result{Err: panicError(r)})
		}
	}()

	value, err := qt.task.Fn()
	if err != nil {
		metrics.completedFail.Add(1)
	} else {
		metrics.completedOK.Add(1)
	}
	qt.future.resolve(Result{Value: value, Err: err})
}

func panicError(r any) error {
	return fmt.Errorf("bulkhead: task panicked: %v", r)
}
