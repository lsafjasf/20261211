package timerreconfig

import (
	"sync/atomic"
	"time"
)

type schedulerMetrics struct {
	scheduled atomic.Uint64
	fired     atomic.Uint64
	canceled  atomic.Uint64
	panics    atomic.Uint64
	reconfigs atomic.Uint64

	wakeSum   atomic.Int64
	wakeCount atomic.Uint64
	wakeMax   atomic.Int64

	startSum   atomic.Int64
	startCount atomic.Uint64
	startMax   atomic.Int64
}

func (m *schedulerMetrics) observeWake(d time.Duration) {
	v := int64(d)
	if v < 0 {
		v = 0
	}
	m.wakeSum.Add(v)
	m.wakeCount.Add(1)
	for {
		old := m.wakeMax.Load()
		if v <= old || m.wakeMax.CompareAndSwap(old, v) {
			return
		}
	}
}

func (m *schedulerMetrics) observeStart(d time.Duration) {
	v := int64(d)
	if v < 0 {
		v = 0
	}
	m.startSum.Add(v)
	m.startCount.Add(1)
	for {
		old := m.startMax.Load()
		if v <= old || m.startMax.CompareAndSwap(old, v) {
			return
		}
	}
}

func average(sum int64, count uint64) time.Duration {
	if count == 0 {
		return 0
	}
	return time.Duration(sum / int64(count))
}
