package main

import (
	"leb128strict/leb128"
)

func newCountMap() map[string]int {
	return map[string]int{
		"valid": 0, "overflow": 0, "non_canonical": 0, "truncated": 0, "panic": 0,
	}
}

// safeDecode invokes the strict decoder and converts any unexpected panic into
// an abnormal-termination signal instead of crashing the whole run.
func safeDecode(buf []byte) (value uint64, n, status int, panicked bool) {
	defer func() {
		if r := recover(); r != nil {
			panicked = true
			status = -1
		}
	}()
	value, n, status = leb128.DecodeUvarint(buf)
	return
}

func runMutationAndRoundtrip() (MutationResult, RoundTripResult) {
	familyCounts := map[string]int{
		"canonical_control":        0,
		"non_canonical_redundancy": 0,
		"overflow_bound":           0,
		"truncation":               0,
	}
	familyOrder := []string{
		"canonical_control", "non_canonical_redundancy", "overflow_bound", "truncation",
	}
	expectedCounts := newCountMap()
	observedCounts := newCountMap()

	rt := RoundTripResult{}
	var wire []byte
	classificationErrors, unstable, panics := 0, 0, 0
	familyIndex, inFamily := 0, 0

	generateSamples(func(s Sample) {
		familyCounts[familyOrder[familyIndex]]++
		inFamily++
		if inFamily == samplesPerFamily {
			familyIndex++
			inFamily = 0
		}

		// Two independent decodes must agree: stable classification.
		v1, n1, st1, panic1 := safeDecode(s.buf)
		v2, n2, st2, panic2 := safeDecode(s.buf)
		if panic1 || panic2 {
			panics++
			observedCounts["panic"]++
			return
		}
		if st1 != st2 || n1 != n2 || v1 != v2 {
			unstable++
		}

		observedCounts[statusNames[st1]]++
		expectedCounts[statusNames[s.expected]]++
		if st1 != s.expected {
			classificationErrors++
		}

		// Legal-value checks only apply to the canonical control family.
		if s.expected != leb128.StatusValid {
			return
		}
		rt.Samples++
		if st1 != leb128.StatusValid {
			return
		}
		if equalBytes(leb128.EncodeUvarint(v1), s.buf) {
			rt.Restored++
		}
		// The strict field boundary must equal the lenient baseline boundary.
		_, baseN, _ := leb128.BaselineDecodeUvarint(s.buf)
		rt.BoundaryChecks++
		if baseN != n1 {
			rt.BoundaryViolations++
		}
		wire = leb128.AppendUvarint(wire, v1)
	})

	// Sequential sweep over every valid field concatenated into one stream.
	reader := leb128.NewFieldReader(wire)
	for _, ok := reader.Next(); ok; _, ok = reader.Next() {
	}
	if reader.Offset() != len(wire) {
		rt.BoundaryViolations++
	}
	if rt.Samples > 0 {
		rt.RestorationRate = float64(rt.Restored) / float64(rt.Samples)
	}

	mutation := MutationResult{
		Samples:              sumCounts(observedCounts),
		FamilyCounts:         familyCounts,
		ExpectedCounts:       expectedCounts,
		ObservedCounts:       observedCounts,
		AbnormalTerminations: panics,
		ClassificationErrors: classificationErrors,
		UnstableCount:        unstable,
	}
	return mutation, rt
}

func equalBytes(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func sumCounts(m map[string]int) int {
	total := 0
	for _, v := range m {
		total += v
	}
	return total
}
