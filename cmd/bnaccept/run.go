package main

import (
	"encoding/binary"
	"math"
	"math/rand"
	"testing"

	"boundednested"
	"boundednested/internal/corpus"
)

func defaultLimits() boundednested.Limits {
	return boundednested.DefaultLimits()
}

func hardMemoryLimit() uint64 {
	return boundednested.HardMemoryLimit
}

func run(legalSamples, hostileCount, repeats, targetMS int) report {
	rep := report{Gates: make(map[string]bool)}
	rep.Legal = runLegal(legalSamples)
	rep.Malformed = runMalformed(hostileCount)
	rep.OOB = runOOB(100_000)
	rep.Allocation = runHostileAllocation()
	rep.Performance = measurePerformance(repeats, targetMS)

	rss, err := peakRSS()
	if err != nil {
		rep.Memory = memoryReport{Source: "getrusage failed: " + err.Error()}
	} else {
		rep.Memory = memoryReport{
			PeakRSSBytes: rss,
			PeakRSSMiB:   float64(rss) / (1 << 20),
			LimitBytes:   hardMemoryLimit(),
			WithinLimit:  rss <= hardMemoryLimit(),
			Source:       "getrusage(RUSAGE_SELF).ru_maxrss",
		}
	}

	rep.Gates["legal_success_100_percent"] =
		rep.Legal.Parsed == rep.Legal.Samples && rep.Legal.SuccessRate == 1
	rep.Gates["checksum_mismatches_zero"] = rep.Legal.ChecksumMismatches == 0
	rep.Gates["malformed_all_rejected"] =
		rep.Malformed.Accepted == 0 && rep.Malformed.Rejected == rep.Malformed.Samples
	rep.Gates["panic_count_zero"] = rep.Malformed.Panics == 0
	rep.Gates["out_of_bounds_access_zero"] = rep.OOB.Violations == 0
	rep.Gates["memory_within_256_mib"] = rep.Memory.WithinLimit
	rep.Gates["hostile_allocation_bounded"] = rep.Allocation.Bounded
	rep.Gates["time_within_125_percent"] = rep.Performance.WithinTimeBudget
	rep.Gates["concurrency_drop_at_most_25_percent"] = rep.Performance.WithinConcurrencyBudget
	return rep
}

func runLegal(samples int) legalReport {
	result := legalReport{Samples: samples}
	r := rand.New(rand.NewSource(0x4_0050))
	for i := 0; i < samples; i++ {
		root, err := corpus.Legal(r)
		if err != nil {
			result.ParseErrors++
			continue
		}
		want, ok := corpus.Checksum(root)
		if !ok {
			result.ChecksumMismatches++
		}
		data, err := boundednested.Encode(root)
		if err != nil {
			result.ParseErrors++
			continue
		}
		got, err := boundednested.Parse(data)
		if err != nil {
			result.ParseErrors++
			continue
		}
		result.Parsed++
		have, ok := corpus.Checksum(got)
		if !ok || have != want {
			result.ChecksumMismatches++
		}
		_, _, _, depth, ok := corpus.Counts(got)
		if !ok {
			result.ChecksumMismatches++
		} else if depth > result.MaxObservedDepth {
			result.MaxObservedDepth = depth
		}
	}
	if samples > 0 {
		result.SuccessRate = float64(result.Parsed) / float64(samples)
	}
	return result
}

func runMalformed(samples int) malformedReport {
	result := malformedReport{
		Samples:       samples,
		FamilyCounts:  make(map[string]int),
		ObservedCodes: make(map[string]int),
	}
	r := rand.New(rand.NewSource(0xbad5eed))
	bases := make([][]byte, 64)
	for i := range bases {
		root, err := corpus.Legal(r)
		if err != nil {
			panic(err)
		}
		data, err := boundednested.Encode(root)
		if err != nil {
			panic(err)
		}
		bases[i] = data
	}
	depthBomb := buildDepthBomb(80)

	for i := 0; i < samples; i++ {
		family := i % 8
		data, name := makeMutant(r, family, bases[i%len(bases)], depthBomb)
		result.FamilyCounts[name]++
		root, err, panicked := parseNoPanic(data)
		if panicked {
			result.Panics++
			continue
		}
		if root != nil || err == nil {
			result.Accepted++
			continue
		}
		result.Rejected++
		var classified *boundednested.Error
		if asBoundedError(err, &classified) {
			result.ObservedCodes[string(classified.Code)]++
		} else {
			result.ObservedCodes["unclassified"]++
		}
	}
	result.UnexpectedAccept = result.Accepted
	return result
}

func makeMutant(r *rand.Rand, family int, base, depthBomb []byte) ([]byte, string) {
	switch family {
	case 0:
		cut := r.Intn(len(base))
		return append([]byte(nil), base[:cut]...), "truncated_prefix"
	case 1:
		data := append([]byte(boundednested.Magic), 8)
		count := uint64(1) << 40
		if r.Intn(2) == 0 {
			count = math.MaxUint64/2 + uint64(r.Int31())
		}
		return binary.BigEndian.AppendUint64(data, count), "huge_leaf_count"
	case 2:
		data := append([]byte(boundednested.Magic), 0)
		count := uint64(1) << 40
		if r.Intn(2) == 0 {
			count = math.MaxUint64 - uint64(r.Int31())
		}
		return binary.BigEndian.AppendUint64(data, count), "huge_child_count"
	case 3:
		return append([]byte(boundednested.Magic), 3, 0, 0, 0, 0, 0, 0, 0, 0), "bad_width"
	case 4:
		return []byte{0, 0, 0, 0}, "bad_magic"
	case 5:
		data := append([]byte(nil), base...)
		return append(data, 0), "trailing_byte"
	case 6:
		return append([]byte(nil), depthBomb...), "depth_bomb"
	default:
		data := append([]byte(boundednested.Magic), 8)
		count := uint64(100)
		data = binary.BigEndian.AppendUint64(data, count)
		return append(data, make([]byte, 10+r.Intn(100))...), "truncated_leaf_payload"
	}
}

func buildDepthBomb(depth int) []byte {
	data := make([]byte, 0, len(boundednested.Magic)+depth*9+9)
	data = append(data, boundednested.Magic...)
	for i := 0; i < depth; i++ {
		data = append(data, 0)
		data = binary.BigEndian.AppendUint64(data, 1)
	}
	data = append(data, 0)
	return binary.BigEndian.AppendUint64(data, 0)
}

func runOOB(attempts int) oobReport {
	leaf := mustLeaf8(0, 1, 2, 3, 4, 5, 6, 7)
	root := boundednested.NewArray(boundednested.NewArray(leaf), mustLeaf8(9))
	data, err := boundednested.Encode(root)
	if err != nil {
		panic(err)
	}
	parsed, err := boundednested.Parse(data)
	if err != nil {
		panic(err)
	}
	parsedLeaf, _ := parsed.Child(0)
	parsedLeaf, _ = parsedLeaf.Child(0)

	result := oobReport{Attempts: attempts}
	for i := 0; i < attempts; i++ {
		ok, panicked := probeOutOfRange(parsed, parsedLeaf, uint64(i))
		if ok || panicked {
			result.Violations++
		}
	}
	return result
}

func probeOutOfRange(root, leaf *boundednested.Node, i uint64) (accepted bool, panicked bool) {
	defer func() {
		if recover() != nil {
			panicked = true
		}
	}()
	switch i % 5 {
	case 0:
		_, accepted = leaf.Uint64At(leaf.Count() + i)
	case 1:
		_, accepted = leaf.Child(i)
	case 2:
		_, accepted = root.Child(root.Count() + i)
	case 3:
		_, accepted = root.Uint64At(i)
	default:
		_, accepted = leaf.Uint64At(math.MaxUint64)
	}
	return accepted, false
}

func runHostileAllocation() allocation {
	data := append([]byte(boundednested.Magic), 0)
	data = binary.BigEndian.AppendUint64(data, math.MaxUint64)
	const runs = 10_000
	allocs := testing.AllocsPerRun(runs, func() {
		if _, err := boundednested.Parse(data); err == nil {
			panic("huge child declaration accepted")
		}
	})
	const maxAllowed = 4.0
	return allocation{
		HostileParses:  runs,
		AllocsPerParse: allocs,
		MaxAllowed:     maxAllowed,
		Bounded:        allocs <= maxAllowed,
	}
}

func parseNoPanic(data []byte) (root *boundednested.Node, err error, panicked bool) {
	defer func() {
		if recover() != nil {
			root = nil
			err = nil
			panicked = true
		}
	}()
	root, err = boundednested.Parse(data)
	return root, err, false
}

func asBoundedError(err error, target **boundednested.Error) bool {
	for err != nil {
		if classified, ok := err.(*boundednested.Error); ok {
			*target = classified
			return true
		}
		break
	}
	return false
}

func mustLeaf8(values ...uint64) *boundednested.Node {
	leaf, err := boundednested.NewLeaf(8, values)
	if err != nil {
		panic(err)
	}
	return leaf
}
