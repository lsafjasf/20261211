package tracing

import (
	"context"
	"testing"
)

// BenchmarkStartEndSampled 测量被采样 Span 全生命周期（入队）开销。
func BenchmarkStartEndSampled(b *testing.B) {
	tr, _ := newTestTracer(b, 1.0, 64<<20)
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, sp := tr.Start(ctx, "span")
		sp.SetAttr("k", "v")
		sp.End()
	}
}

// BenchmarkStartEndUnsampled 测量未采样 Span 的最小热路径开销。
func BenchmarkStartEndUnsampled(b *testing.B) {
	tr, _ := newTestTracer(b, 0.0, 64<<20)
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, sp := tr.Start(ctx, "span")
		sp.End()
	}
}

// BenchmarkNestedChain 测量 8 层父子链的整体开销。
func BenchmarkNestedChain(b *testing.B) {
	tr, _ := newTestTracer(b, 0.5, 64<<20)
	ctx := context.Background()
	const depth = 8
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		runChain(tr, ctx, depth)
	}
}

func runChain(tr *Tracer, ctx context.Context, depth int) {
	if depth == 0 {
		return
	}
	c, sp := tr.Start(ctx, "nested")
	runChain(tr, c, depth-1)
	sp.End()
}

// BenchmarkHotSwapContention 在持续热切换压力下测量 Span 开销，
// 量化热切换对热路径的 CPU 影响。
func BenchmarkHotSwapContention(b *testing.B) {
	tr, _ := newTestTracer(b, 0.5, 64<<20)
	ctx := context.Background()

	stop := make(chan struct{})
	go func() {
		rates := []float64{0, 0.1, 0.5, 1}
		i := 0
		for {
			select {
			case <-stop:
				return
			default:
				_ = tr.UpdateConfig(Config{SampleRate: rates[i%4], BufferBytes: 64 << 20})
				i++
			}
		}
	}()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, sp := tr.Start(ctx, "span")
		sp.End()
	}
	b.StopTimer()
	close(stop)
}

// BenchmarkRingBufferEnqueue 单独测量环形队列入队开销。
func BenchmarkRingBufferEnqueue(b *testing.B) {
	rb := NewRingBuffer(64 << 20)
	rec := Record{}
	rec.setName("bench")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if !rb.Enqueue(rec) {
			b.StopTimer()
			rb = NewRingBuffer(64 << 20)
			b.StartTimer()
		}
	}
}

// BenchmarkBaselineNoTracing 提供无追踪基线，用于计算吞吐/CPU 增量。
func BenchmarkBaselineNoTracing(b *testing.B) {
	ctx := context.Background()
	type ctxKey struct{}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = context.WithValue(ctx, ctxKey{}, i)
	}
}
