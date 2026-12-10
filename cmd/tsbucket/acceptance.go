package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"math/rand"
	"os"
	"runtime"
	"sort"
	"time"

	"tsbucket"
)

const acceptanceSeed = 80375

func runAcceptance(args []string) error {
	fs := flag.NewFlagSet("acceptance", flag.ContinueOnError)
	legalSequences := fs.Int("legal-sequences", 100_000,
		"deterministic legal sequences to encode and decode")
	maxLength := fs.Int("max-length", 24, "maximum values per generated legal sequence")
	largeValues := fs.Int("large-values", 2_000_000,
		"values in the timed single-block recovery")
	reportPath := fs.String("report", "artifacts/acceptance-report.json",
		"JSON report path; empty disables writing")
	if err := fs.Parse(args); err != nil {
		return err
	}

	rng := rand.New(rand.NewSource(acceptanceSeed))
	report := Report{
		Schema:    "tsbucket-acceptance/v1",
		GoVersion: runtime.Version(),
		Platform:  fmt.Sprintf("%s/%s", runtime.GOOS, runtime.GOARCH),
		Config: ReportConfig{
			LegalSequences:    *legalSequences,
			MaxSequenceLength: *maxLength,
			LargeBlockValues:  *largeValues,
			ReportPath:        *reportPath,
		},
	}

	legal := runLegalCorpus(rng, *legalSequences, *maxLength)
	illegal := runIllegalPhase(rng)
	recovery, memory := runRecoveryAndMemory(*largeValues)

	report.Legal = legal
	report.Illegal = illegal
	report.Recovery = recovery
	report.Memory = memory
	report.GeneratedAt = time.Now().UTC().Format(time.RFC3339Nano)
	report.Pass = legalPass(legal) && illegal.RecognitionRate == 1.0 &&
		recovery.Pass && memory.Pass

	if *reportPath != "" {
		if err := os.MkdirAll(dirOf(*reportPath), 0o755); err != nil {
			return err
		}
		data, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(*reportPath, append(data, '\n'), 0o644); err != nil {
			return err
		}
		fmt.Println("report:", *reportPath)
	}

	fmt.Printf("legal consistency: %f (%d/%d values)\n",
		legal.ValueConsistencyRate, legal.MatchedValues, legal.Values)
	fmt.Printf("illegal recognition: %f (%d/%d blocks)\n",
		illegal.RecognitionRate, illegal.Rejected, illegal.Blocks)
	fmt.Printf("large recovery median=%.2fms worst=%.2fms limit=%dms pass=%v\n",
		recovery.MedianMS, recovery.WorstMS, int(recovery.LimitMS), recovery.Pass)
	fmt.Printf("peak RSS=%.1f MiB hard limit=%d MiB pass=%v\n",
		memory.PeakRSSMiB, memory.HardLimitBytes/(1024*1024), memory.Pass)
	if !report.Pass {
		return fmt.Errorf("acceptance failed")
	}
	return nil
}

func dirOf(p string) string {
	for i := len(p) - 1; i >= 0; i-- {
		if p[i] == '/' {
			return p[:i]
		}
	}
	return "."
}

func legalPass(l LegalReport) bool {
	return l.ValueConsistencyRate == 1.0
}

func runLegalCorpus(rng *rand.Rand, sequences, maxLength int) LegalReport {
	var out LegalReport
	for i := 0; i < sequences; i++ {
		width, values := generateLegalSequence(rng, maxLength)
		block, _, err := tsbucket.EncodeBlock(values, tsbucket.WithBucketWidth(width))
		if err != nil {
			panic(fmt.Errorf("legal encode failed: %w", err))
		}
		got, rep, err := tsbucket.DecodeBlock(block)
		if err != nil {
			panic(fmt.Errorf("legal decode failed: %w", err))
		}
		if len(got) != len(values) {
			panic("legal length mismatch")
		}
		for j := range values {
			if got[j] == values[j] {
				out.MatchedValues++
			}
			out.Values++
		}
		out.Sequences++
		out.EncodedBytes += len(block)
		out.RawBytes += len(values) * 8
		out.CrossBucketTransitions += rep.CrossBucketTransitions
		out.NegativeDeltas += rep.NegativeDeltas
	}
	out.ValueConsistencyRate = float64(out.MatchedValues) / float64(out.Values)
	out.CompressedToRawRatio = float64(out.EncodedBytes) / float64(out.RawBytes)
	return out
}

func runIllegalPhase(rng *rand.Rand) IllegalReport {
	blocks := runIllegalCorpus(rng)
	categories := map[string]int{}
	rejected := 0
	for _, blk := range blocks {
		opts := []tsbucket.DecodeOption{}
		if blk.category == "negative_delta" {
			opts = append(opts, tsbucket.RejectNegativeDeltas())
		}
		_, _, err := tsbucket.DecodeBlock(blk.data, opts...)
		if err != nil {
			rejected++
			categories[blk.category]++
		} else {
			categories[blk.category] += 0
		}
	}
	return IllegalReport{
		Blocks:          len(blocks),
		Rejected:        rejected,
		RecognitionRate: float64(rejected) / float64(len(blocks)),
		Categories:      categories,
	}
}

func runRecoveryAndMemory(largeValues int) (RecoveryReport, MemoryReport) {
	block, values := buildLargeBlock(largeValues)

	var heapBefore, heapAfter runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&heapBefore)
	decoded, _, err := tsbucket.DecodeBlock(block,
		tsbucket.WithDecodeLimits(tsbucket.Limits{MaxCount: tsbucket.HardMaxCount}))
	if err != nil {
		panic(err)
	}
	runtime.ReadMemStats(&heapAfter)
	if len(decoded) != len(values) {
		panic("large block length mismatch")
	}

	runs := timeRecovery(block)
	sort.Float64s(runs)
	median := runs[len(runs)/2]
	worst := runs[len(runs)-1]
	const limitMS = 2000.0

	decodedBytes := int64(largeValues) * 8
	heapDelta := int64(heapAfter.TotalAlloc - heapBefore.TotalAlloc)
	peakRSS := tsbucket.PeakRSSBytes()
	const hardLimit = int64(tsbucket.HardMemoryBytes)
	const additionalBudget = int64(32 * 1024 * 1024)

	mem := MemoryReport{
		PeakRSSBytes:          peakRSS,
		PeakRSSMiB:            float64(peakRSS) / (1024 * 1024),
		DecodedValuesBytes:    decodedBytes,
		DecoderHeapDeltaBytes: heapDelta,
		AdditionalBudgetBytes: additionalBudget,
		HardLimitBytes:        hardLimit,
		Pass:                  peakRSS <= hardLimit,
	}
	rec := RecoveryReport{
		Values:   largeValues,
		RunMS:    runs,
		MedianMS: median,
		WorstMS:  worst,
		LimitMS:  limitMS,
		Pass:     worst <= limitMS,
	}
	return rec, mem
}
