package tracing

import (
	"context"
	"time"
)

// TraceID 为 16 字节的链路全局唯一标识。
type TraceID [16]byte

// SpanID 为 8 字节的 Span 唯一标识。
type SpanID [8]byte

// SpanContext 随 context.Context 在父子 Span 之间传播。
// 采样标记一旦在根 Span 确定即不可变，保证整条 Trace 决策一致。
type SpanContext struct {
	TraceID TraceID
	SpanID  SpanID
	Sampled bool
}

type spanContextKey struct{}

// spanContextNode 是自定义 context 节点，直接内联持有 SpanContext，
// 避免 context.WithValue 的接口装箱与额外 valueCtx 分配。
type spanContextNode struct {
	parent context.Context
	sc     SpanContext
}

func (n *spanContextNode) Deadline() (time.Time, bool) {
	return n.parent.Deadline()
}

func (n *spanContextNode) Done() <-chan struct{} {
	return n.parent.Done()
}

func (n *spanContextNode) Err() error {
	return n.parent.Err()
}

func (n *spanContextNode) Value(key any) any {
	if _, ok := key.(spanContextKey); ok {
		return n.sc
	}
	return n.parent.Value(key)
}

// ContextWithSpanContext 将 SpanContext 注入 context。
func ContextWithSpanContext(ctx context.Context, sc SpanContext) context.Context {
	return &spanContextNode{parent: ctx, sc: sc}
}

// SpanContextFromContext 提取 SpanContext；不存在时返回 false。
func SpanContextFromContext(ctx context.Context) (SpanContext, bool) {
	sc, ok := ctx.Value(spanContextKey{}).(SpanContext)
	return sc, ok
}

// idGenerator 以进程级全局计数器 + 随机前缀混合生成标识，
// 保证同一进程内多个 Tracer 实例之间也不会产生重复 ID。
type idGenerator struct {
	// 由 randomIDState 初始化，运行中不再变化；不同实例前缀不同。
	prefix [8]byte
}

// globalIDCounter 为进程级单调计数器，跨所有 Tracer 共享。
var globalIDCounter uint64

func newIDGenerator() *idGenerator {
	return &idGenerator{prefix: randomIDState()}
}

// newTraceID 生成一个新的 TraceID。
func (g *idGenerator) newTraceID() TraceID {
	var tid TraceID
	copy(tid[:8], g.prefix[:])
	n := mixID(atomicAddUint64(&globalIDCounter, 1), g.prefix)
	putUint64(tid[8:], n)
	return tid
}

// newSpanID 生成一个新的 SpanID。
func (g *idGenerator) newSpanID() SpanID {
	var sid SpanID
	n := mixID(atomicAddUint64(&globalIDCounter, 1), g.prefix)
	putUint64(sid[:], n)
	return sid
}

// newRootIDs 一次取号同时派生根 Span 的 TraceID 与 SpanID，
// 把两次全局原子操作降为一次，二者基于同一序号不同盐值，仍全局唯一。
func (g *idGenerator) newRootIDs() (TraceID, SpanID) {
	var tid TraceID
	var sid SpanID
	copy(tid[:8], g.prefix[:])
	seq := atomicAddUint64(&globalIDCounter, 1)
	putUint64(tid[8:], mixID(seq, g.prefix))
	putUint64(sid[:], mixID(seq^0xa5a5_5a5a_9669_6996, g.prefix))
	return tid, sid
}
