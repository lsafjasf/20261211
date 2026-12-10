package tracing

import (
	"context"
	"testing"
)

func TestInjectExtractRoundTrip(t *testing.T) {
	sc := SpanContext{
		TraceID: TraceID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16},
		SpanID:  SpanID{17, 18, 19, 20, 21, 22, 23, 24},
		Sampled: true,
	}
	carrier := MapCarrier{}
	Inject(sc, carrier)

	got, err := Extract(carrier)
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	if got != sc {
		t.Fatalf("round trip 不一致: got=%+v want=%+v", got, sc)
	}
}

func TestExtractRejectsMalformed(t *testing.T) {
	cases := map[string]string{
		"缺段":    "00-abc-01",
		"长度非法":  "00-short-1234567890abcdef-01",
		"非十六进制": "00-zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz-1234567890abcdef-01",
	}
	for name, v := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Extract(MapCarrier{TraceParentHeader: v}); err == nil {
				t.Fatal("非法 traceparent 应返回错误")
			}
		})
	}
	if _, err := Extract(MapCarrier{}); err == nil {
		t.Fatal("缺少 header 应返回错误")
	}
}

func TestCrossProcessChainContinues(t *testing.T) {
	tr, exp := newTestTracer(t, 1.0, 1<<20)

	// 上游服务创建根 Span 并注入 carrier。
	ctx, root := tr.Start(context.Background(), "upstream")
	rootSpanID := root.Context().SpanID
	carrier := MapCarrier{}
	InjectContext(ctx, carrier)
	root.End()

	// 下游服务从 carrier 恢复 context 并续接子 Span。
	downCtx, err := ExtractIntoContext(context.Background(), carrier)
	if err != nil {
		t.Fatal(err)
	}
	_, child := tr.Start(downCtx, "downstream")
	if !child.IsSampled() {
		t.Fatal("跨进程后采样标记丢失，链断裂")
	}
	if child.Context().TraceID != root.Context().TraceID {
		t.Fatal("跨进程后 TraceID 不一致")
	}
	child.End()
	tr.Flush()

	recs := exp.snapshot()
	if len(recs) != 2 {
		t.Fatalf("记录数 = %d, want 2", len(recs))
	}
	var childRec Record
	for _, r := range recs {
		if r.SpanName() == "downstream" {
			childRec = r
		}
	}
	// 注意：root.End() 后实例已回池复用，ID 必须在 End 前捕获。
	if childRec.ParentID != rootSpanID {
		t.Fatal("下游 Span 未指向上游 SpanID")
	}
}
