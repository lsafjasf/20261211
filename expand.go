package walcap

import (
	"fmt"
	"time"
)

type ExpansionResult struct {
	CapacityBytes    int64
	Generation       uint64
	Duration         time.Duration
	TemporaryBytes   int64
	ValidDataBytes   int64
	TemporaryRatio   float64
	Durable          bool
	ExpansionApplied bool
}

// Expand raises the durable capacity limit online. Committed segments are not
// copied or rewritten; the change is one alternating manifest slot plus fsync.
func (w *WAL) Expand(additionalBytes int64) (ExpansionResult, error) {
	if additionalBytes <= 0 {
		return ExpansionResult{}, fmt.Errorf("walcap: expansion must be positive")
	}
	return w.expand(additionalBytes)
}

func (w *WAL) expand(additionalBytes int64) (ExpansionResult, error) {
	w.expandMu.Lock()
	defer w.expandMu.Unlock()

	started := time.Now()
	w.mu.Lock()
	if err := w.stateError(); err != nil {
		w.mu.Unlock()
		return ExpansionResult{}, err
	}
	generation := w.manifestGen
	oldCapacity := w.capacity
	newCapacity := oldCapacity + additionalBytes
	if newCapacity < oldCapacity {
		w.mu.Unlock()
		return ExpansionResult{}, fmt.Errorf("walcap: capacity overflow")
	}
	if w.opts.MaxCapacityBytes > 0 && newCapacity > w.opts.MaxCapacityBytes {
		newCapacity = w.opts.MaxCapacityBytes
	}
	if newCapacity <= oldCapacity {
		w.mu.Unlock()
		return ExpansionResult{}, fmt.Errorf("%w: %d", ErrCapacityExceeded, oldCapacity)
	}
	valid := w.committed
	w.mu.Unlock()

	slot, err := persistManifest(w.opts.Dir, manifestSlot{
		generation: generation,
		capacity:   oldCapacity,
	}, newCapacity)
	if err != nil {
		return ExpansionResult{}, fmt.Errorf("walcap: persist expansion: %w", err)
	}

	elapsed := time.Since(started)
	w.mu.Lock()
	w.capacity = newCapacity
	w.manifestGen = slot.generation
	w.expansions++
	w.lastExpansionDuration = elapsed
	if elapsed > w.maxExpansionDuration {
		w.maxExpansionDuration = elapsed
	}
	// Dual-slot updates do not create a scratch file. Segment growth is lazy
	// and exact, so expansion itself contributes no temporary data bytes.
	w.expansionTempBytes = 0
	w.signalSpace()
	w.mu.Unlock()

	ratio := 0.0
	if valid > 0 {
		ratio = 0 / float64(valid)
	}
	return ExpansionResult{
		CapacityBytes:    newCapacity,
		Generation:       slot.generation,
		Duration:         elapsed,
		TemporaryBytes:   0,
		ValidDataBytes:   valid,
		TemporaryRatio:   ratio,
		Durable:          true,
		ExpansionApplied: true,
	}, nil
}
