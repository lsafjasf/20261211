package tracing

import "sync/atomic"

// SamplingDecision 为根 Span 的采样决策。
type SamplingDecision int

const (
	// DecisionDrop 表示该 Trace 不记录。
	DecisionDrop SamplingDecision = iota
	// DecisionRecord 表示该 Trace 全量记录。
	DecisionRecord
)

// Sampler 只对根 Span 做决策。子 Span 直接继承父 SpanContext.Sampled，
// 因此配置热切换不会撕裂任何一条进行中的 Trace。
type Sampler interface {
	Decide(sc SpanContext) SamplingDecision
}

// ProbabilisticSampler 为概率采样器。
// 基于 TraceID 尾 64 位做确定性比较：同一 TraceID 永远得到同一决策，
// 配置通过 atomic.Pointer 热替换，读取无锁。
type ProbabilisticSampler struct {
	store *configStore
	// threshold = rate * 2^64，配置变更时整体替换。
	threshold atomic.Uint64
}

// NewProbabilisticSampler 依据当前配置初始化采样器。
func NewProbabilisticSampler(store *configStore) *ProbabilisticSampler {
	s := &ProbabilisticSampler{store: store}
	s.threshold.Store(rateToThreshold(store.load().SampleRate))
	return s
}

// Decide 实现 Sampler。rate=0 时全丢弃，rate=1 时全记录。
func (s *ProbabilisticSampler) Decide(sc SpanContext) SamplingDecision {
	// 直接使用最新阈值：新 Trace 即刻按新配置采样，
	// 已在途 Trace 的子 Span 不经过此函数，故不受影响。
	threshold := s.threshold.Load()
	if threshold == 0 {
		return DecisionDrop
	}
	if threshold == ^uint64(0) {
		return DecisionRecord
	}
	tail := uint64FromBytes(sc.TraceID[8:])
	if tail < threshold {
		return DecisionRecord
	}
	return DecisionDrop
}

// Update 从配置存储同步最新采样率，配置热切换时调用。
func (s *ProbabilisticSampler) Update() {
	s.threshold.Store(rateToThreshold(s.store.load().SampleRate))
}

// rateToThreshold 将 [0,1] 概率映射为 64 位比较阈值。
func rateToThreshold(rate float64) uint64 {
	switch {
	case rate <= 0:
		return 0
	case rate >= 1:
		return ^uint64(0)
	default:
		// float64 乘法在接近 1 时可能回绕，单独夹取。
		v := rate * float64(^uint64(0))
		if v >= float64(^uint64(0)) {
			return ^uint64(0) - 1
		}
		return uint64(v)
	}
}
