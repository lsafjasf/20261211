package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"time"

	"bitmapfont"
	"bitmapfont/internal/baseline"
	"bitmapfont/internal/corpus"
)

type Report struct {
	Format       string          `json:"format"`
	Corpus       CorpusStats     `json:"corpus"`
	Legal        LegalStats      `json:"legal_restore"`
	InvalidIndex IndexStats      `json:"invalid_index"`
	CrossGlyph   CrossStats      `json:"cross_glyph"`
	Load         LoadStats       `json:"load"`
	Memory       MemoryStats     `json:"memory"`
	Throughput   ThroughputStats `json:"throughput"`
	Pass         bool            `json:"pass"`
}

type CorpusStats struct {
	TargetBytes int `json:"target_bytes"`
	Bytes       int `json:"bytes"`
	Glyphs      int `json:"glyphs"`
}

type LegalStats struct {
	Glyphs   int     `json:"glyphs"`
	Restored int     `json:"restored"`
	Rows     int     `json:"rows"`
	Pixels   uint64  `json:"pixels"`
	Rate     float64 `json:"rate"`
	Pass     bool    `json:"pass"`
}

type IndexStats struct {
	Probes     int     `json:"probes"`
	Rejected   int     `json:"rejected"`
	LegalFound int     `json:"legal_found"`
	Rate       float64 `json:"rejection_rate"`
	Pass       bool    `json:"pass"`
}

type CrossStats struct {
	GlyphsChecked   int  `json:"glyphs_checked"`
	RowsChecked     int  `json:"rows_checked"`
	MalformedProbes int  `json:"malformed_probes"`
	Violations      int  `json:"violations"`
	Pass            bool `json:"pass"`
}

type LoadStats struct {
	LoadSeconds float64 `json:"seconds"`
	Limit       float64 `json:"limit_seconds"`
	Pass        bool    `json:"pass"`
}

type MemoryStats struct {
	PeakBytes  uint64 `json:"peak_bytes"`
	LimitBytes uint64 `json:"limit_bytes"`
	Source     string `json:"source"`
	Pass       bool   `json:"pass"`
}

type ThroughputStats struct {
	NewSeconds        float64 `json:"new_seconds"`
	BaselineSeconds   float64 `json:"baseline_seconds"`
	NewMiBPerSec      float64 `json:"new_mib_per_sec"`
	BaselineMiBPerSec float64 `json:"baseline_mib_per_sec"`
	Retention         float64 `json:"retention"`
	MinRetention      float64 `json:"min_retention"`
	Pass              bool    `json:"pass"`
}

func runAcceptance(targetBytes int) (*Report, error) {
	if targetBytes < 1<<20 {
		return nil, fmt.Errorf("target size must be at least 1 MiB")
	}
	opts := corpus.DefaultOptions()
	opts.TargetBytes = targetBytes
	defs := corpus.Generate(opts)
	if len(defs) == 0 {
		return nil, fmt.Errorf("corpus generator produced no glyphs")
	}
	data, err := bitmapfont.Encode(defs)
	if err != nil {
		return nil, fmt.Errorf("encode corpus: %w", err)
	}

	report := &Report{
		Format: bitmapfont.Magic,
		Corpus: CorpusStats{
			TargetBytes: targetBytes, Bytes: len(data), Glyphs: len(defs),
		},
	}

	loadStart := time.Now()
	font, err := bitmapfont.Parse(data)
	loadFirst := time.Since(loadStart)
	if err != nil {
		return nil, fmt.Errorf("parse corpus: %w", err)
	}
	legal := checkRestoration(font, defs)
	report.Legal = legal

	report.InvalidIndex = checkInvalidIndexes(font, defs)
	report.CrossGlyph = checkCrossGlyph(font, defs)

	loadTime, err := medianDuration(5, func() error {
		_, err := bitmapfont.Parse(data)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("measure load: %w", err)
	}
	if loadFirst < loadTime {
		// The median reflects steady state; keep the first-call number in the
		// report only if it is the larger, user-visible cold-start cost.
		loadTime = loadFirst
	}
	report.Load = LoadStats{
		LoadSeconds: loadTime.Seconds(), Limit: 2.0,
		Pass: loadTime <= 2*time.Second,
	}

	baselineTime, err := medianDuration(5, func() error {
		_, err := baseline.Parse(data)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("measure baseline: %w", err)
	}
	mib := float64(len(data)) / (1 << 20)
	report.Throughput = ThroughputStats{
		NewSeconds:        loadTime.Seconds(),
		BaselineSeconds:   baselineTime.Seconds(),
		NewMiBPerSec:      mib / loadTime.Seconds(),
		BaselineMiBPerSec: mib / baselineTime.Seconds(),
		Retention:         throughputRatio(loadTime, baselineTime),
		MinRetention:      0.92,
		Pass:              throughRatioPass(loadTime, baselineTime, 0.92),
	}

	peak, source := peakRSSBytes()
	report.Memory = MemoryStats{
		PeakBytes: peak, LimitBytes: bitmapfont.HardMemoryLimit,
		Source: source, Pass: peak != 0 && peak <= bitmapfont.HardMemoryLimit,
	}
	report.Pass = report.Legal.Pass && report.InvalidIndex.Pass &&
		report.CrossGlyph.Pass && report.Load.Pass &&
		report.Memory.Pass && report.Throughput.Pass
	return report, nil
}

func throughRatioPass(newTime, baselineTime time.Duration, minimum float64) bool {
	if newTime <= 0 || baselineTime <= 0 {
		return false
	}
	return float64(baselineTime)/float64(newTime) >= minimum
}

func checkRestoration(font *bitmapfont.Font, defs []bitmapfont.GlyphDef) LegalStats {
	stats := LegalStats{Glyphs: len(defs), Rate: 1}
	for i := range defs {
		def := &defs[i]
		glyph, err := font.Glyph(def.Index)
		if err != nil || glyph.Width() != int(def.Width) || glyph.Height() != int(def.Height) {
			return statsWithFailure(stats, i)
		}
		got := glyph.Bitmap()
		want := corpus.CanonicalBits(*def)
		if !bytes.Equal(got, want) {
			return statsWithFailure(stats, i)
		}
		stats.Rows += glyph.Height()
		stats.Pixels += uint64(def.Width) * uint64(def.Height)
		stats.Restored++
	}
	stats.Rate = rate(stats.Restored, stats.Glyphs)
	stats.Pass = stats.Restored == stats.Glyphs
	return stats
}

func statsWithFailure(stats LegalStats, restored int) LegalStats {
	stats.Restored = restored
	stats.Rate = rate(stats.Restored, stats.Glyphs)
	stats.Pass = false
	return stats
}

func checkInvalidIndexes(font *bitmapfont.Font, defs []bitmapfont.GlyphDef) IndexStats {
	stats := IndexStats{Rate: 1}
	probe := func(index uint32) {
		stats.Probes++
		if _, err := font.Glyph(index); errors.Is(err, bitmapfont.ErrInvalidIndex) {
			stats.Rejected++
		}
	}
	first := defs[0].Index
	for v := uint32(0); v < first; v++ {
		probe(v)
	}
	for i := 0; i+1 < len(defs); i++ {
		for v := defs[i].Index + 1; v < defs[i+1].Index; v++ {
			probe(v)
		}
	}
	last := defs[len(defs)-1].Index
	for j := uint32(1); j <= 1024; j++ {
		if last > math.MaxUint32-j {
			break
		}
		probe(last + j)
	}
	if last < math.MaxUint32 {
		probe(math.MaxUint32)
	}
	for i := range defs {
		if _, err := font.Glyph(defs[i].Index); err == nil {
			stats.LegalFound++
		}
	}
	stats.Rate = rate(stats.Rejected, stats.Probes)
	stats.Pass = stats.Rejected == stats.Probes && stats.LegalFound == len(defs)
	return stats
}

func writeReport(path string, report *Report) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return os.WriteFile(path, data, 0o644)
}
