package tracing

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// Exporter 消费导出的 Span 记录。实现必须保证 goroutine 安全。
type Exporter interface {
	Export(rec Record)
}

// ExporterFunc 便于以函数形式提供 Exporter。
type ExporterFunc func(Record)

// Export 实现 Exporter。
func (f ExporterFunc) Export(rec Record) { f(rec) }

// nopExporter 为缺省空导出器。
type nopExporter struct{}

func (nopExporter) Export(Record) {}

// Option 配置 Tracer。
type Option func(*Tracer)

// WithExporter 指定导出器。
func WithExporter(e Exporter) Option {
	return func(t *Tracer) { t.exporter = e }
}

// WithDrainInterval 指定后台批量导出轮询间隔。
func WithDrainInterval(d time.Duration) Option {
	return func(t *Tracer) { t.drainInterval = d }
}

// Tracer 为 Span 工厂，持有采样器、配置与有界缓冲。
type Tracer struct {
	store    *configStore
	sampler  *ProbabilisticSampler
	ids      *idGenerator
	buffer   *RingBuffer
	exporter Exporter

	drainInterval time.Duration

	startedSpans atomic.Uint64
	sampledSpans atomic.Uint64

	stopOnce sync.Once
	stop     chan struct{}
	done     chan struct{}
}

// New 依据初始配置构造 Tracer 并启动后台导出协程。
func New(cfg Config, opts ...Option) (*Tracer, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	t := &Tracer{
		store:         newConfigStore(cfg),
		ids:           newIDGenerator(),
		exporter:      nopExporter{},
		drainInterval: 5 * time.Millisecond,
		stop:          make(chan struct{}),
		done:          make(chan struct{}),
	}
	t.sampler = NewProbabilisticSampler(t.store)
	t.buffer = NewRingBuffer(cfg.BufferBytes)
	for _, opt := range opts {
		opt(t)
	}
	go t.drainLoop()
	return t, nil
}

// Store 暴露配置存储，供 Watcher 热更新。
func (t *Tracer) Store() *configStore { return t.store }

// UpdateConfig 以编程方式热切换配置，立即对后续新建 Trace 生效。
func (t *Tracer) UpdateConfig(cfg Config) error {
	if err := t.store.store(cfg); err != nil {
		return err
	}
	t.sampler.Update()
	return nil
}

// CurrentConfig 返回当前生效配置的副本。
func (t *Tracer) CurrentConfig() Config {
	return *t.store.load()
}

// OnConfigRefreshed 在外部 Watcher 刷新后同步采样阈值。
func (t *Tracer) OnConfigRefreshed() {
	t.sampler.Update()
}

// Start 创建一个 Span 并把其 SpanContext 写入返回的 context。
// 父 context 含 SpanContext 时继承 TraceID 与采样标记；
// 否则作为根 Span，按当前采样率做唯一一次决策。
func (t *Tracer) Start(ctx context.Context, name string) (context.Context, *Span) {
	t.startedSpans.Add(1)

	now := time.Now().UnixNano()
	// 在触碰 Span 池之前先快照父 SpanContext。父 Span 可能已 End 回池
	// 并被其他 goroutine 复用，先取值可避免与复用方产生数据竞争。
	parent, hasParent := SpanContextFromContext(ctx)
	var sampled bool
	var scCopy SpanContext

	span := spanPool.Get().(*Span)
	span.tracer = t
	span.startNano = now

	if hasParent {
		// 子 Span：完整继承，绝不重新采样，父子链不可能断裂。
		span.sc = SpanContext{
			TraceID: parent.TraceID,
			SpanID:  t.ids.newSpanID(),
			Sampled: parent.Sampled,
		}
		span.parentID = parent.SpanID
		sampled = parent.Sampled
	} else {
		// 根 Span：唯一的采样决策点。
		tid, sid := t.ids.newRootIDs()
		span.sc = SpanContext{
			TraceID: tid,
			SpanID:  sid,
		}
		span.sc.Sampled = t.sampler.Decide(span.sc) == DecisionRecord
		sampled = span.sc.Sampled
		if span.sc.Sampled {
			t.sampledSpans.Add(1)
		}
	}
	span.setName(name)

	if !sampled {
		// 未采样 Span 无需保留实例，回收并返回共享 no-op。
		// 子 Span 的标记与父级一致时直接复用父 context，零新增分配；
		// 仅根 Span（无父 context）需要包一层携带首次决策。
		scCopy = span.sc
		span.recycle()
		if hasParent && parent.Sampled == sampled {
			return ctx, noopSpan
		}
		// 用回收前的快照构造 context，不再触碰回池对象。
		return ContextWithSpanContext(ctx, scCopy), noopSpan
	}
	out := ContextWithSpanContext(ctx, span.sc)
	return out, span
}

// drainLoop 后台批量导出，降低逐 Span 的通知与调度开销。
func (t *Tracer) drainLoop() {
	defer close(t.done)
	ticker := time.NewTicker(t.drainInterval)
	defer ticker.Stop()
	for {
		select {
		case <-t.stop:
			t.drainAll()
			return
		case <-ticker.C:
			t.drainAll()
		}
	}
}

// drainBatch 单次最多导出的条数，避免长时间占用导出协程。
const drainBatch = 4096

func (t *Tracer) drainAll() {
	for range drainBatch {
		rec, ok := t.buffer.Dequeue()
		if !ok {
			return
		}
		t.exporter.Export(rec)
	}
}

// Flush 同步导出当前缓冲中的全部记录，主要用于测试与优雅停机。
func (t *Tracer) Flush() {
	for {
		rec, ok := t.buffer.Dequeue()
		if !ok {
			return
		}
		t.exporter.Export(rec)
	}
}

// Shutdown 停止后台协程并导出残余缓冲，可重复调用。
func (t *Tracer) Shutdown() {
	t.stopOnce.Do(func() { close(t.stop) })
	<-t.done
}

// Stats 为运行指标快照。
type Stats struct {
	StartedSpans uint64
	SampledRoots uint64
	Enqueued     uint64
	Dropped      uint64
	BufferBytes  uint64
	Capacity     uint64
}

// Snapshot 返回当前运行指标。
func (t *Tracer) Snapshot() Stats {
	return Stats{
		StartedSpans: t.startedSpans.Load(),
		SampledRoots: t.sampledSpans.Load(),
		Enqueued:     t.buffer.Enqueued(),
		Dropped:      t.buffer.Dropped(),
		BufferBytes:  t.buffer.MemoryBytes(),
		Capacity:     t.buffer.Capacity(),
	}
}
