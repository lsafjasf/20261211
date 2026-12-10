package timing

import (
	"math"
	"os"
	"strings"
	"sync"
	"time"
)

var (
	bootOnce sync.Once
	bootName string
)

func bootID() string {
	bootOnce.Do(func() {
		data, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
		if err == nil {
			bootName = strings.TrimSpace(string(data))
		}
	})
	return bootName
}

func (s *FileStore) stateNow(state *fileState, mono time.Duration, wall time.Time) (time.Time, bool) {
	changed := false
	if state.BootID != bootID() || int64(mono) < state.AnchorMono {
		state.BootID = bootID()
		state.AnchorLogical = wall.UnixNano()
		state.AnchorMono = int64(mono)
		state.RatePPM = 0
		state.Reference = state.Reference[:0]
		changed = true
	}
	elapsed := float64(int64(mono)-state.AnchorMono) * (1 + state.RatePPM/1e6)
	logical := state.AnchorLogical + int64(elapsed)
	if logical < state.LastLogical {
		logical = state.LastLogical
		changed = true
	}
	return time.Unix(0, logical), changed
}

func (s *FileStore) Now() time.Time {
	var now time.Time
	_ = s.withState(false, func(_ *fileState, current time.Time) error {
		now = current
		return nil
	})
	return now
}

func (s *FileStore) TryAcquire(task, owner string, ttl time.Duration) (Lease, bool, error) {
	if ttl <= 0 {
		return Lease{}, false, ErrInvalidTTL
	}
	var result Lease
	var acquired bool
	err := s.withState(true, func(state *fileState, now time.Time) error {
		if state.Completed[task] {
			return nil
		}
		if current, ok := state.Leases[task]; ok {
			if now.UnixNano() < current.ExpiresAt {
				return nil
			}
			delete(state.Leases, task)
		}
		state.NextToken++
		current := fileLease{
			Task:      task,
			Owner:     owner,
			Token:     state.NextToken,
			ExpiresAt: now.Add(ttl).UnixNano(),
		}
		state.Leases[task] = current
		state.LastLogical = maxInt64(state.LastLogical, now.UnixNano())
		result = leaseFromFile(current)
		acquired = true
		return nil
	})
	return result, acquired, err
}

func (s *FileStore) Renew(lease Lease, ttl time.Duration) (Lease, bool, error) {
	if ttl <= 0 {
		return Lease{}, false, ErrInvalidTTL
	}
	var result Lease
	var renewed bool
	err := s.withState(true, func(state *fileState, now time.Time) error {
		current, ok := state.Leases[lease.Task]
		if !ok || !sameFileLease(current, lease) {
			return nil
		}
		if now.UnixNano() >= current.ExpiresAt {
			delete(state.Leases, lease.Task)
			return nil
		}
		current.ExpiresAt = now.Add(ttl).UnixNano()
		state.Leases[lease.Task] = current
		state.LastLogical = maxInt64(state.LastLogical, now.UnixNano())
		result = leaseFromFile(current)
		renewed = true
		return nil
	})
	return result, renewed, err
}

func (s *FileStore) Release(lease Lease) (bool, error) {
	var released bool
	err := s.withState(true, func(state *fileState, _ time.Time) error {
		current, ok := state.Leases[lease.Task]
		if !ok || !sameFileLease(current, lease) {
			return nil
		}
		delete(state.Leases, lease.Task)
		released = true
		return nil
	})
	return released, err
}

func (s *FileStore) Valid(lease Lease) (bool, error) {
	var valid bool
	err := s.withState(false, func(state *fileState, now time.Time) error {
		current, ok := state.Leases[lease.Task]
		valid = ok && sameFileLease(current, lease) && now.UnixNano() < current.ExpiresAt
		return nil
	})
	return valid, err
}

func (s *FileStore) Complete(task string, lease Lease) (bool, error) {
	var completed bool
	err := s.withState(true, func(state *fileState, now time.Time) error {
		current, ok := state.Leases[task]
		if !ok || !sameFileLease(current, lease) || now.UnixNano() >= current.ExpiresAt {
			return nil
		}
		delete(state.Leases, task)
		state.Completed[task] = true
		state.LastLogical = maxInt64(state.LastLogical, now.UnixNano())
		completed = true
		return nil
	})
	return completed, err
}

func (s *FileStore) IsCompleted(task string) (bool, error) {
	var completed bool
	err := s.withState(false, func(state *fileState, _ time.Time) error {
		completed = state.Completed[task]
		return nil
	})
	return completed, err
}

// ObserveReference updates the persisted drift estimate used by every
// process. Samples are aggregated under the same file lock as lease changes.
func (s *FileStore) ObserveReference(sample ReferenceSample) (bool, error) {
	if sample.Remote.IsZero() || sample.Received < sample.Sent {
		return false, nil
	}
	var accepted bool
	err := s.withState(true, func(state *fileState, now time.Time) error {
		mono := systemMono(time.Now())
		rtt := sample.Received - sample.Sent
		referenceAtReceive := sample.Remote.Add(rtt / 2)
		elapsed := time.Duration(float64(mono-sample.Received) * (1 + state.RatePPM/1e6))
		remoteNow := referenceAtReceive.Add(elapsed)
		if absDuration(remoteNow.Sub(now)) > s.step {
			return nil
		}
		accepted = true
		state.Reference = append(state.Reference, fileSample{
			AtMono:     int64(mono),
			RemoteTime: remoteNow.UnixNano(),
		})
		if len(state.Reference) > 64 {
			state.Reference = state.Reference[len(state.Reference)-64:]
		}
		if len(state.Reference) >= 8 {
			span := state.Reference[len(state.Reference)-1].AtMono - state.Reference[0].AtMono
			if span >= int64(100*time.Millisecond) {
				rate := estimateFileRate(state.Reference)
				rate = clampFloat(rate, 0.95, 1.05)
				state.AnchorLogical = now.UnixNano()
				state.AnchorMono = int64(mono)
				state.RatePPM = (rate - 1) * 1e6
			}
		}
		return nil
	})
	return accepted, err
}

func (s *FileStore) RatePPM() (float64, error) {
	var ppm float64
	err := s.withState(false, func(state *fileState, _ time.Time) error {
		ppm = state.RatePPM
		return nil
	})
	return ppm, err
}

func estimateFileRate(samples []fileSample) float64 {
	originAt := samples[0].AtMono
	originRemote := samples[0].RemoteTime
	var sx, sy, sxx, sxy float64
	n := float64(len(samples))
	for _, sample := range samples {
		x := float64(sample.AtMono - originAt)
		y := float64(sample.RemoteTime - originRemote)
		sx += x
		sy += y
		sxx += x * x
		sxy += x * y
	}
	den := n*sxx - sx*sx
	if den == 0 {
		return 1
	}
	rate := (n*sxy - sx*sy) / den
	if math.IsNaN(rate) || math.IsInf(rate, 0) {
		return 1
	}
	return rate
}

func leaseFromFile(lease fileLease) Lease {
	return Lease{
		Task:      lease.Task,
		Owner:     lease.Owner,
		Token:     lease.Token,
		ExpiresAt: time.Unix(0, lease.ExpiresAt),
	}
}

func sameFileLease(current fileLease, lease Lease) bool {
	return current.Task == lease.Task &&
		current.Owner == lease.Owner &&
		current.Token == lease.Token
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
