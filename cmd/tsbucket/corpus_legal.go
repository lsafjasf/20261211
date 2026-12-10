package main

import "math/rand"

// legalWidths are the bucket widths exercised by the deterministic corpus.
// They span sub-microsecond through hourly nanosecond buckets.
var legalWidths = []int64{
	1, 7, 1_000, 1_000_000, 1_000_000_000, 60_000_000_000, 3_600_000_000_000,
}

// generateLegalSequence builds one deterministic, always-valid timestamp
// sequence. Negative deltas are allowed, but every reconstructed timestamp
// stays inside the non-negative int64 domain. The same seed always yields the
// same sequence, which keeps the acceptance report reproducible.
func generateLegalSequence(rng *rand.Rand, maxLength int) (width int64, values []int64) {
	width = legalWidths[rng.Intn(len(legalWidths))]
	length := 1 + rng.Intn(maxLength)
	values = make([]int64, 0, length)

	// Anchor the base so roughly a third of the values land on a different
	// bucket than their predecessor, while keeping room for large deltas.
	base := rng.Int63n(width*int64(length)*2 + 1)
	values = append(values, base)

	cur := base
	for i := 1; i < length; i++ {
		delta := sampleDelta(rng, width)
		next := cur + delta
		if next < 0 || delta == 0 && rng.Intn(2) == 0 {
			next = cur + abs64(delta)
			if next < 0 {
				next = cur
			}
		}
		values = append(values, next)
		cur = next
	}
	return width, values
}

// sampleDelta produces the skewed delta distribution of the legal corpus:
// most steps are tiny one-byte magnitudes, a minority span whole buckets, and
// about a fifth are negative to exercise the explicit sign path.
func sampleDelta(rng *rand.Rand, width int64) int64 {
	var magnitude int64
	switch rng.Intn(10) {
	case 0, 1, 2, 3, 4:
		magnitude = rng.Int63n(128) // single-byte varint
	case 5, 6:
		magnitude = rng.Int63n(100_000) + 1
	case 7:
		magnitude = rng.Int63n(1_000_000_000) + 1
	default:
		magnitude = rng.Int63n(width*3+1) + 1 // bucket-spanning
	}
	if rng.Intn(100) < 19 {
		return -magnitude
	}
	return magnitude
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}
