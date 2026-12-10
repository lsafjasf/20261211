package bulkhead

import (
	"sync"
	"sync/atomic"
	"time"
)

// Config 是调度器配置。
type Config struct {
	// WorkerCount 执行上下文（worker/线程）数量。
	WorkerCount int
	// WorkerQueueDepth 每个 worker 的有界任务通道深度。
	WorkerQueueDepth int
	// DeferredCapacity 延后队列容量，决定故障期内存上限。
	DeferredCapacity int
	// RestartDelay 故障 worker 重启前的冷却时间。
	RestartDelay time.Duration
	// OnFence 围栏生效时的回调（可用于测量隔离生效耗时），可为 nil。
	OnFence func(contextID int, at time.Time)
}

// Dispatcher 按执行上下文隔离的任务调度器。
type Dispatcher struct {
	cfg      Config
	workers  []*worker
	deferred *deferredQueue
	metrics  Metrics

	mu       sync.RWMutex
	rr       atomic.Int32
	stopOnce sync.Once
	stop     chan struct{}
	wg       sync.WaitGroup
	fatalCh  chan fatalSignal
	drainSig chan struct{}
}

// New 创建并启动调度器。
func New(cfg Config) *Dispatcher {
	if cfg.WorkerCount <= 0 {
		cfg.WorkerCount = 8
	}
	if cfg.WorkerQueueDepth <= 0 {
		cfg.WorkerQueueDepth = 256
	}
	if cfg.DeferredCapacity <= 0 {
		cfg.DeferredCapacity = 4096
	}
	if cfg.RestartDelay <= 0 {
		cfg.RestartDelay = 200 * time.Millisecond
	}

	d := &Dispatcher{
		cfg:      cfg,
		workers:  make([]*worker, cfg.WorkerCount),
		deferred: newDeferredQueue(cfg.DeferredCapacity),
		stop:     make(chan struct{}),
		fatalCh:  make(chan fatalSignal, cfg.WorkerCount),
		drainSig: make(chan struct{}, 1),
	}
	for i := range d.workers {
		d.workers[i] = newWorker(i, cfg.WorkerQueueDepth)
	}
	d.start()
	return d
}

func (d *Dispatcher) start() {
	for _, w := range d.workers {
		d.runWorker(w)
	}
	d.wg.Add(2)
	go d.fenceLoop()
	go d.drainLoop()
}

// requeue 把故障 worker 残留的任务安全送回延后队列。
func (d *Dispatcher) requeue(qt queuedTask) {
	if d.deferred.Enqueue(qt, d.stop) {
		d.metrics.deferred.Add(1)
		d.signalDrain()
		return
	}
	d.metrics.rejected.Add(1)
	qt.future.resolve(Result{Err: ErrServiceStopped})
}

// runWorker 启动单个 worker goroutine。
func (d *Dispatcher) runWorker(w *worker) {
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		w.run(d.fatalCh, &d.metrics, d.stop, d.requeue)
	}()
}
