package bulkhead

import "sync/atomic"

// Metrics 汇总服务运行期指标，所有字段均以原子方式读取。
type Metrics struct {
	submitted       atomic.Int64
	completedOK     atomic.Int64
	completedFail   atomic.Int64
	deferred        atomic.Int64
	deferredDrained atomic.Int64
	rejected        atomic.Int64
	fences          atomic.Int64
	fatalPanics     atomic.Int64
}

// Snapshot 是 Metrics 的静态快照。
type Snapshot struct {
	Submitted       int64
	CompletedOK     int64
	CompletedFail   int64
	Deferred        int64
	DeferredDrained int64
	Rejected        int64
	Fences          int64
	FatalPanics     int64
}

// Snapshot 返回当前指标快照。
func (m *Metrics) Snapshot() Snapshot {
	return Snapshot{
		Submitted:       m.submitted.Load(),
		CompletedOK:     m.completedOK.Load(),
		CompletedFail:   m.completedFail.Load(),
		Deferred:        m.deferred.Load(),
		DeferredDrained: m.deferredDrained.Load(),
		Rejected:        m.rejected.Load(),
		Fences:          m.fences.Load(),
		FatalPanics:     m.fatalPanics.Load(),
	}
}

// SuccessRate 计算已完成请求的成功率，无请求时返回 1。
func (s Snapshot) SuccessRate() float64 {
	done := s.CompletedOK + s.CompletedFail
	if done == 0 {
		return 1
	}
	return float64(s.CompletedOK) / float64(done)
}
