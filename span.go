package tracing

import (
	"sync"
	"sync/atomic"
	"time"
)

var spanPool = sync.Pool{
	New: func() any { return &Span{} },
}

// noopSpan 为未采样路径共享的只读空 Span，不产生每请求分配。
// 其 ended 预置为 true，End 直接返回。
var noopSpan = func() *Span {
	s := &Span{}
	s.ended.Store(true)
	return s
}()

// Span 表示一次被追踪的操作。未被采样的 Span 仍可正常
// SetAttr/End，但其结束不会进入导出缓冲，热路径开销极小。
type Span struct {
	tracer    *Tracer
	sc        SpanContext
	parentID  SpanID
	rec       Record
	startNano int64
	endNano   int64
	ended     atomic.Bool
}

// Context 返回该 Span 的不可变 SpanContext。
func (s *Span) Context() SpanContext { return s.sc }

func (s *Span) setName(name string) {
	s.rec.setName(name)
}

// SetAttr 追加属性，超过 maxAttrs 的部分被忽略以维持定长记录。
func (s *Span) SetAttr(key, value string) {
	if !s.sc.Sampled {
		return
	}
	s.rec.addAttr(key, value)
}

// End 结束 Span；仅被采样的 Span 会生成记录并入有界缓冲。
// 重复调用安全，仅第一次生效。
func (s *Span) End() {
	if s == noopSpan {
		return
	}
	if !s.ended.CompareAndSwap(false, true) {
		return
	}
	if !s.sc.Sampled {
		s.recycle()
		return
	}
	s.endNano = time.Now().UnixNano()

	rec := Record{
		TraceID:   s.sc.TraceID,
		SpanID:    s.sc.SpanID,
		ParentID:  s.parentID,
		StartNano: s.startNano,
		EndNano:   s.endNano,
	}
	rec.Name = s.rec.Name
	rec.nameLen = s.rec.nameLen
	rec.Attrs = s.rec.Attrs
	rec.attrCount = s.rec.attrCount

	// 满载即丢弃并计数，绝不阻塞业务线程或突破内存上限。
	s.tracer.buffer.Enqueue(rec)
	s.recycle()
}

// IsSampled 报告该 Span 是否属于被采样的 Trace。
func (s *Span) IsSampled() bool { return s.sc.Sampled }

// recycle 清空 Span 并归还池，复用内存降低热路径分配。
func (s *Span) recycle() {
	s.tracer = nil
	// sc 保留以便 End 后读取 Context()，Start 会整体覆写；
	// parentID 必须清零，避免池复用时根 Span 残留陈旧父 ID。
	s.parentID = SpanID{}
	s.rec = Record{}
	s.startNano = 0
	s.endNano = 0
	s.ended.Store(false)
	spanPool.Put(s)
}
