package rollout

import "time"

type Status struct {
	Phase             Phase      `json:"phase"`
	NewWeightPercent  float64    `json:"new_weight_percent"`
	OldView           string     `json:"old_view,omitempty"`
	NewView           string     `json:"new_view,omitempty"`
	OldReadOnly       bool       `json:"old_read_only"`
	OldRetained       bool       `json:"old_retained"`
	RetentionDeadline *time.Time `json:"retention_deadline,omitempty"`
	Requests          uint64     `json:"requests"`
	OldRequests       uint64     `json:"old_requests"`
	NewRequests       uint64     `json:"new_requests"`
	P50Milliseconds   float64    `json:"p50_ms"`
	P99Milliseconds   float64    `json:"p99_ms"`
	LatencySamples    int        `json:"latency_samples"`
}

func (r *Router) Status() Status {
	state := r.state.Load()
	latency := r.latencies.snapshot()

	r.mu.Lock()
	deadline := r.retentionDeadline
	r.mu.Unlock()

	status := Status{
		Phase:            state.phase,
		NewWeightPercent: float64(state.newWeight) / 100,
		OldRetained:      state.old != nil,
		Requests:         r.requests.Load(),
		OldRequests:      r.oldRequests.Load(),
		NewRequests:      r.newRequests.Load(),
		P50Milliseconds:  float64(latency.P50.Nanoseconds()) / 1e6,
		P99Milliseconds:  float64(latency.P99.Nanoseconds()) / 1e6,
		LatencySamples:   latency.Count,
	}
	if state.old != nil {
		status.OldView = state.old.Name()
		status.OldReadOnly = state.old.ReadOnly()
	}
	if state.new != nil {
		status.NewView = state.new.Name()
	}
	if !deadline.IsZero() {
		status.RetentionDeadline = &deadline
	}
	return status
}
