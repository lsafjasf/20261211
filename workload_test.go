package tracing

import (
	"context"
	"strconv"
	"sync/atomic"
	"testing"
)

// 业务侧计数器，保证工作不被编译器优化掉。
var workloadSink atomic.Uint64

// businessWork 模拟一次真实请求的业务工作量：字符串处理、
// 哈希累加和几次 map 操作，使追踪开销占整体 CPU 的比例贴近线上。
func businessWork(ctx context.Context, i int) {
	s := "req-" + strconv.Itoa(i)
	var h uint64 = 1469598103934665603
	// 约 10µs 的稳定 CPU 工作量，贴近真实请求中的序列化/计算/聚合。
	for k := 0; k < 1000; k++ {
		for _, c := range s {
			h ^= uint64(c) + uint64(k)
			h *= 1099511628211
		}
	}
	m := map[string]int{"a": 1, "b": 2, "c": 3, "d": 4, "e": 5}
	total := 0
	for k := 0; k < 500; k++ {
		for _, v := range m {
			total += v + k
		}
	}
	workloadSink.Add(h + uint64(total))
}

// handleRequestTracing 为启用追踪的请求处理（含 3 层 Span）。
func handleRequestTracing(tr *Tracer, i int) {
	ctx, root := tr.Start(context.Background(), "request")
	ctx, svc := tr.Start(ctx, "service")
	businessWork(ctx, i)
	_, dao := tr.Start(ctx, "dao")
	dao.End()
	svc.End()
	root.End()
}

// handleRequestPlain 为完全不接入追踪的对照请求，业务逻辑完全相同。
func handleRequestPlain(i int) {
	businessWork(context.Background(), i)
}

// BenchmarkWorkloadPlain 测量无追踪基线的整体请求成本。
func BenchmarkWorkloadPlain(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		handleRequestPlain(i)
	}
}

// BenchmarkWorkloadTraced10pct 测量 10% 采样（典型线上水位）的整体请求成本。
func BenchmarkWorkloadTraced10pct(b *testing.B) {
	tr, _ := newTestTracer(b, 0.1, 64<<20)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		handleRequestTracing(tr, i)
	}
}

// BenchmarkWorkloadTracedFull 测量 100% 采样（最坏情况）的整体请求成本。
func BenchmarkWorkloadTracedFull(b *testing.B) {
	tr, _ := newTestTracer(b, 1.0, 64<<20)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		handleRequestTracing(tr, i)
	}
}

// BenchmarkWorkloadTracedZero 测量完全关闭采样时的常驻成本。
func BenchmarkWorkloadTracedZero(b *testing.B) {
	tr, _ := newTestTracer(b, 0.0, 64<<20)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		handleRequestTracing(tr, i)
	}
}
