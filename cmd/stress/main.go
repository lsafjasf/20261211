package main

import (
	"encoding/json"
	"fmt"
	"os"

	"leb128strict/leb128"
)

const statusNameCount = 4

var statusNames = [statusNameCount]string{"valid", "overflow", "non_canonical", "truncated"}

// MutationResult aggregates the 100k mutation run.
type MutationResult struct {
	Samples              int            `json:"samples"`
	FamilyCounts         map[string]int `json:"family_counts"`
	ExpectedCounts       map[string]int `json:"expected_counts"`
	ObservedCounts       map[string]int `json:"observed_counts"`
	AbnormalTerminations int            `json:"abnormal_terminations"`
	ClassificationErrors int            `json:"classification_errors"`
	UnstableCount        int            `json:"unstable_count"`
}

// RoundTripResult aggregates legal-value restoration and boundary checks.
type RoundTripResult struct {
	Samples            int     `json:"samples"`
	Restored           int     `json:"restored"`
	RestorationRate    float64 `json:"restoration_rate"`
	BoundaryChecks     int     `json:"boundary_checks"`
	BoundaryViolations int     `json:"boundary_violations"`
}

// Report is the acceptance artifact written to disk.
type Report struct {
	UID            string                 `json:"uid"`
	GoVersion      string                 `json:"go_version"`
	Profile        map[string]interface{} `json:"profile"`
	Mutation       MutationResult         `json:"mutation"`
	LegalRoundtrip RoundTripResult        `json:"legal_roundtrip"`
	Memory         MemoryResult           `json:"memory"`
	Throughput     ThroughputResult       `json:"throughput"`
	Gates          map[string]bool        `json:"gates"`
	AllPassed      bool                   `json:"all_passed"`
}

func main() {
	mutation, roundtrip := runMutationAndRoundtrip()
	memory := measureMemory()
	throughput := measureThroughput()

	report := Report{
		UID:       "4-0041",
		GoVersion: goVersion(),
		Profile: map[string]interface{}{
			"classification_codes": statusNames[:],
			"encoding":             "unsigned LEB128 / Base128",
			"max_bits":             64,
			"max_bytes":            leb128.MaxBytes,
			"strict_canonical":     true,
			"wire_compatible":      "canonical Protocol Buffers-style uint64 varint",
		},
		Mutation:       mutation,
		LegalRoundtrip: roundtrip,
		Memory:         memory,
		Throughput:     throughput,
	}
	report.Gates = map[string]bool{
		"mutation_sample_count":                  mutation.Samples == 100000,
		"zero_abnormal_terminations":             mutation.AbnormalTerminations == 0,
		"stable_classification":                  mutation.UnstableCount == 0 && mutation.ClassificationErrors == 0,
		"legal_restoration_100_percent":          roundtrip.RestorationRate == 1,
		"adjacent_boundaries_unchanged":          roundtrip.BoundaryViolations == 0,
		"peak_memory_within_64_mib":              memory.WithinLimit,
		"throughput_slowdown_at_most_25_percent": throughput.WithinGate,
	}
	report.AllPassed = true
	for _, passed := range report.Gates {
		if !passed {
			report.AllPassed = false
		}
	}

	out, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		panic(err)
	}
	if err := os.WriteFile("artifacts/acceptance-report.json", out, 0o644); err != nil {
		panic(err)
	}
	fmt.Println(string(out))
	if !report.AllPassed {
		os.Exit(1)
	}
}
