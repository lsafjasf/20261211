package tracing

import (
	"context"
	"sync"
	"testing"
	"time"
)

// newTestTracer 构造带收集导出器的 Tracer，测试结束自动关闭。
func newTestTracer(tb testing.TB, rate float64, bufferBytes int) (*Tracer, *collectExporter) {
	tb.Helper()
	exp := &collectExporter{}
	tr, err := New(Config{SampleRate: rate, BufferBytes: bufferBytes}, WithExporter(exp))
	if err != nil {
		tb.Fatalf("New: %v", err)
	}
	tb.Cleanup(tr.Shutdown)
	return tr, exp
}

type collectExporter struct {
	mu      sync.Mutex
	records []Record
}

func (c *collectExporter) Export(r Record) {
	c.mu.Lock()
	c.records = append(c.records, r)
	c.mu.Unlock()
}

func (c *collectExporter) snapshot() []Record {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]Record, len(c.records))
	copy(out, c.records)
	return out
}

func TestStartRootAndChildInheritance(t *testing.T) {
	tr, exp := newTestTracer(t, 1.0, 1<<20)

	ctx, root := tr.Start(context.Background(), "root")
	childCtx, child := tr.Start(ctx, "child")
	_, grand := tr.Start(childCtx, "grand")

	if root.Context().TraceID != child.Context().TraceID ||
		child.Context().TraceID != grand.Context().TraceID {
		t.Fatal("父子 Span 必须共享 TraceID")
	}
	if child.Context().SpanID == root.Context().SpanID {
		t.Fatal("SpanID 必须唯一")
	}
	if !child.IsSampled() || !grand.IsSampled() {
		t.Fatal("rate=1 时整条链都应被采样")
	}
	// ID 在 End 前捕获：End 后 Span 实例回池复用，不得再读取。
	rootID := root.Context().SpanID
	childID := child.Context().SpanID
	grandID := grand.Context().SpanID

	grand.End()
	child.End()
	root.End()
	tr.Flush()

	recs := exp.snapshot()
	if len(recs) != 3 {
		t.Fatalf("导出记录数 = %d, want 3", len(recs))
	}
	// 校验父指针关系，证明链完整。
	byID := map[SpanID]Record{}
	for _, r := range recs {
		byID[r.SpanID] = r
	}
	if byID[childID].ParentID != rootID {
		t.Fatal("child 的 ParentID 未指向 root")
	}
	if byID[grandID].ParentID != childID {
		t.Fatal("grand 的 ParentID 未指向 child")
	}
}

// TestChainIntegrityAcrossHotSwap 是核心 SLO：热切换期间
// 进行中的 Trace 必须保持完整，断裂率要求 < 0.1%。
func TestChainIntegrityAcrossHotSwap(t *testing.T) {
	tr, exp := newTestTracer(t, 1.0, 32<<20)

	const traces = 2000
	const depth = 8
	var wg sync.WaitGroup

	// 一半 goroutine 持续制造深链，另一半疯狂切换采样率。
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < traces/4; i++ {
				ctx, root := tr.Start(context.Background(), "root")
				spans := make([]*Span, 0, depth)
				spans = append(spans, root)
				for d := 1; d < depth; d++ {
					var sp *Span
					ctx, sp = tr.Start(ctx, "child")
					spans = append(spans, sp)
					// 让出时间片，提高与热切换并发交错的概率。
					if d == depth/2 {
						runtimeYield()
					}
				}
				for j := len(spans) - 1; j >= 0; j-- {
					spans[j].End()
				}
			}
		}(w)
	}

	rates := []float64{0, 0.01, 0.5, 1, 0.25}
	wg.Add(1)
	go func() {
		defer wg.Done()
		deadline := time.Now().Add(2 * time.Second)
		i := 0
		for time.Now().Before(deadline) {
			_ = tr.UpdateConfig(Config{
				SampleRate:  rates[i%len(rates)],
				BufferBytes: 32 << 20,
			})
			i++
			runtimeYield()
		}
	}()

	wg.Wait()
	tr.Flush()
	stats := tr.Snapshot()
	t.Logf("链完整性测试: 入队=%d 背压丢弃=%d", stats.Enqueued, stats.Dropped)

	// 按 TraceID 聚合，验证被采样 Trace 的 Span 集合要么完整要么整条缺席。
	byTrace := map[TraceID][]Record{}
	for _, r := range exp.snapshot() {
		byTrace[r.TraceID] = append(byTrace[r.TraceID], r)
	}
	var broken int
	for _, recs := range byTrace {
		if len(recs) != depth {
			broken++
		}
		// 进一步校验父指针闭环。
		ids := map[SpanID]bool{}
		for _, r := range recs {
			ids[r.SpanID] = true
		}
		var roots int
		for _, r := range recs {
			var zeroParent SpanID
			if r.ParentID == zeroParent {
				roots++
				continue
			}
			if !ids[r.ParentID] {
				t.Fatalf("Trace %x 存在悬空父引用，链断裂", r.TraceID)
			}
		}
		if roots != 1 {
			t.Fatalf("Trace 根节点数 = %d, want 1", roots)
		}
	}
	brokenRate := float64(broken) / float64(len(byTrace))
	if len(byTrace) == 0 {
		t.Fatal("未采集到任何 Trace，测试无效")
	}
	if brokenRate >= 0.001 {
		t.Fatalf("父子链断裂率 = %.4f，超过 0.1%% 红线", brokenRate)
	}
	t.Logf("热切换下采样 Trace=%d，断裂=%d，断裂率=%.5f", len(byTrace), broken, brokenRate)
}
