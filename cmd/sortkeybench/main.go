package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"os"
	"runtime"
	"sort"
	"time"

	"mixedkeys"
)

type config struct {
	keys          int
	rounds        int
	maxP99MS      float64
	maxSpaceRatio float64
	output        string
}

type report struct {
	Keys                   int     `json:"keys"`
	LogicalKeys            int     `json:"logical_keys"`
	RoundTripFailures      int     `json:"round_trip_failures"`
	CrossVersionMismatches int     `json:"cross_version_mismatches"`
	SortInversions         int     `json:"sort_inversions"`
	ExpectedGroups         int     `json:"expected_groups"`
	ObservedGroups         int     `json:"observed_groups"`
	GroupMembers           int     `json:"group_members"`
	BadGroupMembers        int     `json:"bad_group_members"`
	BadGroupBoundaries     int     `json:"bad_group_boundaries"`
	GroupingAccuracy       float64 `json:"grouping_accuracy"`
	CompareRounds          int     `json:"compare_rounds"`
	CompareP50MS           float64 `json:"compare_p50_ms"`
	CompareP99MS           float64 `json:"compare_p99_ms"`
	MaxAllowedP99MS        float64 `json:"max_allowed_p99_ms"`
	LegacyWireBytes        int64   `json:"legacy_wire_bytes"`
	ConsistentWireBytes    int64   `json:"consistent_wire_bytes"`
	WireRatio              float64 `json:"wire_ratio"`
	MaxAllowedWireRatio    float64 `json:"max_allowed_wire_ratio"`
	ValidKeysLost          int     `json:"valid_keys_lost"`
	ElapsedMS              float64 `json:"elapsed_ms"`
	Passed                 bool    `json:"passed"`
}

var compareSink int64

func main() {
	cfg := config{}
	flag.IntVar(&cfg.keys, "keys", 1_000_000, "total encoded keys; half use each mode")
	flag.IntVar(&cfg.rounds, "rounds", 25, "timed one-million-comparison rounds")
	flag.Float64Var(&cfg.maxP99MS, "max-p99-ms", 200, "p99 limit for one million comparisons")
	flag.Float64Var(&cfg.maxSpaceRatio, "max-space-ratio", 1.10, "consistent/legacy wire byte limit")
	flag.StringVar(&cfg.output, "output", "artifacts/acceptance-report.json", "JSON report path")
	flag.Parse()

	if cfg.keys < 2 {
		fmt.Fprintln(os.Stderr, "keys must be at least 2")
		os.Exit(2)
	}
	result, err := run(cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	encoded, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	encoded = append(encoded, '\n')
	if err := os.WriteFile(cfg.output, encoded, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("%s\n", encoded)
	if !result.Passed {
		os.Exit(1)
	}
}

func run(cfg config) (report, error) {
	started := time.Now()
	legacyCodec := mixedkeys.MustCodec(mixedkeys.ModeLegacy)
	consistentCodec := mixedkeys.MustCodec(mixedkeys.ModeConsistent)
	logicalCount := (cfg.keys + 1) / 2
	corpus := make([][]byte, 0, cfg.keys)
	expectedGroups := make(map[string]struct{}, logicalCount)
	result := report{
		Keys:                cfg.keys,
		LogicalKeys:         logicalCount,
		MaxAllowedP99MS:     cfg.maxP99MS,
		MaxAllowedWireRatio: cfg.maxSpaceRatio,
		CompareRounds:       cfg.rounds,
	}

	for index := 0; index < logicalCount; index++ {
		key := generatedKey(index, logicalCount)
		expectedGroups[semanticID(key)] = struct{}{}
		legacy, err := legacyCodec.Encode(key)
		if err != nil {
			return report{}, fmt.Errorf("legacy encode key %d: %w", index, err)
		}
		consistent, err := consistentCodec.Encode(key)
		if err != nil {
			return report{}, fmt.Errorf("consistent encode key %d: %w", index, err)
		}
		result.LegacyWireBytes += int64(len(legacy))
		result.ConsistentWireBytes += int64(len(consistent))
		if mixedkeys.Compare(legacy, consistent) != 0 {
			result.CrossVersionMismatches++
		}
		corpus = append(corpus, legacy)
		if len(corpus) < cfg.keys {
			corpus = append(corpus, consistent)
		}
	}
	result.ExpectedGroups = len(expectedGroups)
	for _, encoded := range corpus {
		if err := mixedkeys.Validate(encoded); err != nil {
			result.RoundTripFailures++
			continue
		}
		if _, err := mixedkeys.Decode(encoded); err != nil {
			result.RoundTripFailures++
		}
	}
	expectedGroups = nil
	runtime.GC()

	sorted, err := mixedkeys.Sort(corpus)
	if err != nil {
		return report{}, fmt.Errorf("sort: %w", err)
	}
	var previous mixedkeys.Key
	for index, encoded := range sorted {
		current, err := mixedkeys.Decode(encoded)
		if err != nil {
			return report{}, fmt.Errorf("decode sorted key %d: %w", index, err)
		}
		if index > 0 && oracleCompare(previous, current) > 0 {
			result.SortInversions++
		}
		previous = current
	}
	runtime.GC()

	groups, err := mixedkeys.BuildGroups(corpus)
	if err != nil {
		return report{}, fmt.Errorf("group: %w", err)
	}
	result.ObservedGroups = len(groups.Groups)
	var previousGroupLast mixedkeys.Key
	for groupIndex, group := range groups.Groups {
		if len(group.Keys) == 0 {
			return report{}, fmt.Errorf("empty group %d", groupIndex)
		}
		first, err := mixedkeys.Decode(group.Keys[0])
		if err != nil {
			return report{}, fmt.Errorf("decode group %d: %w", groupIndex, err)
		}
		if groupIndex > 0 && oracleCompare(previousGroupLast, first) >= 0 {
			result.BadGroupBoundaries++
		}
		for _, encoded := range group.Keys {
			member, err := mixedkeys.Decode(encoded)
			if err != nil {
				return report{}, fmt.Errorf("decode group member: %w", err)
			}
			result.GroupMembers++
			if oracleCompare(first, member) != 0 {
				result.BadGroupMembers++
			}
			previousGroupLast = member
		}
	}
	if result.ExpectedGroups > 0 {
		correct := result.BadGroupMembers == 0 &&
			result.BadGroupBoundaries == 0 &&
			result.GroupMembers == len(corpus) &&
			result.ObservedGroups == result.ExpectedGroups
		if correct {
			result.GroupingAccuracy = 1
		}
	}

	runtimes, checksum := measureComparisons(corpus, cfg.rounds)
	compareSink = checksum
	result.CompareP50MS = durationMS(percentile(runtimes, 0.50))
	result.CompareP99MS = durationMS(percentile(runtimes, 0.99))
	result.WireRatio = float64(result.ConsistentWireBytes) / float64(result.LegacyWireBytes)
	result.ValidKeysLost = result.RoundTripFailures
	checksOK := result.RoundTripFailures == 0 &&
		result.CrossVersionMismatches == 0 &&
		result.SortInversions == 0 &&
		result.GroupingAccuracy == 1 &&
		result.ValidKeysLost == 0 &&
		result.WireRatio <= cfg.maxSpaceRatio &&
		result.CompareP99MS <= cfg.maxP99MS
	result.Passed = checksOK
	result.ElapsedMS = durationMS(time.Since(started))
	return result, nil
}

func measureComparisons(corpus [][]byte, rounds int) ([]time.Duration, int64) {
	if rounds < 1 {
		rounds = 1
	}
	const stride = 7919
	n := len(corpus)
	runtimes := make([]time.Duration, rounds)
	var checksum int64
	for round := 0; round < rounds; round++ {
		begin := time.Now()
		for index := 0; index < n; index++ {
			left := corpus[(index*stride+round*31)%n]
			right := corpus[(index*104729+round*17+1)%n]
			checksum += int64(mixedkeys.Compare(left, right))
		}
		runtimes[round] = time.Since(begin)
	}
	return runtimes, checksum
}

func percentile(values []time.Duration, fraction float64) time.Duration {
	if len(values) == 0 {
		return 0
	}
	sort.Slice(values, func(i, j int) bool { return values[i] < values[j] })
	position := int(math.Ceil(fraction*float64(len(values)))) - 1
	position = max(0, min(position, len(values)-1))
	return values[position]
}

func durationMS(value time.Duration) float64 {
	return float64(value) / float64(time.Millisecond)
}
