package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"

	"tailfile/internal/format"
	"tailfile/internal/tailfile"
)

type gateResult struct {
	Pass  bool    `json:"pass"`
	Value float64 `json:"value"`
	Limit float64 `json:"limit"`
	Unit  string  `json:"unit"`
}

type benchReport struct {
	GeneratedAt  string       `json:"generated_at"`
	HealthyOpen  healthyOpen  `json:"healthy_open"`
	Localization localization `json:"localization"`
	ScanOverhead scanOverhead `json:"scan_overhead"`
	Cache        cacheBound   `json:"cache"`
	AllPass      bool         `json:"all_pass"`
}

type healthyOpen struct {
	FileBytes int64      `json:"file_bytes"`
	OpenUS    []int64    `json:"open_us"`
	MaxUS     int64      `json:"max_us"`
	Gate      gateResult `json:"gate"`
}

type localization struct {
	Cases    int                          `json:"cases"`
	Matched  int                          `json:"matched"`
	Accuracy float64                      `json:"accuracy"`
	ByClass  map[string]classLocalization `json:"by_class"`
	Gate     gateResult                   `json:"gate"`
}

type classLocalization struct {
	Cases    int     `json:"cases"`
	Matched  int     `json:"matched"`
	Accuracy float64 `json:"accuracy"`
}

type scanOverhead struct {
	BaselineUS int64      `json:"baseline_us"`
	VerifyUS   int64      `json:"verify_us"`
	Ratio      float64    `json:"ratio"`
	Gate       gateResult `json:"gate"`
}

type cacheBound struct {
	LimitBytes int64      `json:"limit_bytes"`
	PeakBytes  int64      `json:"peak_bytes"`
	Gate       gateResult `json:"gate"`
}

type corruptionCase struct {
	class  tailfile.TailClass
	offset int64
	length int64
	write  func(path string) error
}

func runBench(args []string) error {
	fs := flag.NewFlagSet("bench", flag.ContinueOnError)
	dir := fs.String("dir", "./data/bench", "working directory for the corpus and report")
	openSizeMB := fs.Int("open-size-mb", 256, "healthy open corpus size")
	corpusSizeMB := fs.Int("corpus-size-mb", 32, "fault-injection corpus size")
	cacheMB := fs.Int64("cache-mb", 64, "cache limit in MiB (clamped to 128)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *openSizeMB <= 0 || *corpusSizeMB <= 0 {
		return fmt.Errorf("corpus sizes must be positive")
	}
	if err := os.MkdirAll(*dir, 0o755); err != nil {
		return err
	}
	healthyPath := filepath.Join(*dir, "healthy.log")
	_, err := benchGenerate(healthyPath, *openSizeMB, 64<<10)
	if err != nil {
		return err
	}
	open := measureOpen(healthyPath, 5)
	report := benchReport{GeneratedAt: time.Now().UTC().Format(time.RFC3339)}
	report.HealthyOpen = open

	corpusPath := filepath.Join(*dir, "corpus.log")
	corpusRecords, err := benchGenerate(corpusPath, *corpusSizeMB, 0)
	if err != nil {
		return err
	}
	base, err := os.ReadFile(corpusPath)
	if err != nil {
		return err
	}
	cases := buildCases(base, corpusRecords)
	matched, byClass, err := evaluateCases(cases, filepath.Join(*dir, "case.log"))
	if err != nil {
		return err
	}
	report.Localization = localization{
		Cases: len(cases), Matched: matched, ByClass: map[string]classLocalization{},
	}
	for class, count := range byClass {
		item := classLocalization{Cases: count.cases, Matched: count.matched}
		if item.Cases > 0 {
			item.Accuracy = float64(item.Matched) / float64(item.Cases)
		}
		report.Localization.ByClass[string(class)] = item
	}
	report.Localization.Accuracy = float64(matched) / float64(len(cases))
	report.Localization.Gate = gateResult{
		Pass: matched == len(cases), Value: report.Localization.Accuracy,
		Limit: 1, Unit: "ratio",
	}

	baseline, verify, ratio, err := measurePair(healthyPath, 7, func(path string) error {
		return readCRC(path)
	}, func(path string) error {
		result, err := tailfile.Verify(path, tailfile.Options{CacheBytes: *cacheMB << 20})
		if err != nil {
			return err
		}
		if !result.Healthy {
			return fmt.Errorf("healthy corpus reported %s", result.Error)
		}
		return nil
	})
	if err != nil {
		return err
	}
	report.ScanOverhead = scanOverhead{BaselineUS: baseline, VerifyUS: verify}
	report.ScanOverhead.Ratio = ratio
	report.ScanOverhead.Gate = gateResult{
		Pass:  report.ScanOverhead.Ratio <= 0.10,
		Value: report.ScanOverhead.Ratio, Limit: 0.10, Unit: "ratio",
	}

	cacheLimit := *cacheMB << 20
	if cacheLimit <= 0 {
		cacheLimit = tailfile.DefaultCacheBytes
	}
	if cacheLimit > tailfile.MaxCacheBytes {
		cacheLimit = tailfile.MaxCacheBytes
	}
	peak, err := stressCache(corpusPath, cacheLimit)
	if err != nil {
		return err
	}
	report.Cache = cacheBound{
		LimitBytes: cacheLimit,
		PeakBytes:  peak,
		Gate: gateResult{
			Pass:  peak <= cacheLimit && peak <= tailfile.MaxCacheBytes,
			Value: float64(peak), Limit: float64(cacheLimit),
			Unit: "bytes",
		},
	}
	report.HealthyOpen.Gate = gateResult{
		Pass:  report.HealthyOpen.MaxUS <= 2_000_000,
		Value: float64(report.HealthyOpen.MaxUS), Limit: 2_000_000, Unit: "us",
	}
	report.AllPass = report.HealthyOpen.Gate.Pass &&
		report.Localization.Gate.Pass &&
		report.ScanOverhead.Gate.Pass &&
		report.Cache.Gate.Pass
	if err := writeReport(filepath.Join(*dir, "slo-report.json"), report); err != nil {
		return err
	}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(report); err != nil {
		return err
	}
	if !report.AllPass {
		return fmt.Errorf("SLO gate failed")
	}
	return nil
}

func benchGenerate(path string, sizeMB int, fixedPayload int) ([]tailfile.Record, error) {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	writer, err := tailfile.Create(path, tailfile.Options{})
	if err != nil {
		return nil, err
	}
	target := int64(sizeMB) << 20
	var records []tailfile.Record
	payload := make([]byte, 0, 8<<10)
	for i := 0; writer.Size() < target; i++ {
		size := fixedPayload
		if size == 0 {
			size = 512 + (i*997)%(8<<10)
		}
		if cap(payload) < size {
			payload = make([]byte, size)
		}
		payload = payload[:size]
		for j := range payload {
			payload[j] = byte(i*31 + j*17)
		}
		record, err := writer.Append(payload)
		if err != nil {
			_ = writer.Close()
			return nil, err
		}
		records = append(records, record)
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return records, nil
}

func measureOpen(path string, repeats int) healthyOpen {
	out := healthyOpen{}
	if info, err := os.Stat(path); err == nil {
		out.FileBytes = info.Size()
	}
	for i := 0; i < repeats; i++ {
		started := time.Now()
		file, err := tailfile.Open(path, tailfile.Options{})
		elapsed := time.Since(started).Microseconds()
		if err == nil {
			_ = file.Close()
		}
		out.OpenUS = append(out.OpenUS, elapsed)
		if elapsed > out.MaxUS {
			out.MaxUS = elapsed
		}
	}
	return out
}

func measurePair(path string, repeats int, baseline, candidate func(string) error) (int64, int64, float64, error) {
	if err := baseline(path); err != nil {
		return 0, 0, 0, err
	}
	if err := candidate(path); err != nil {
		return 0, 0, 0, err
	}
	baselineSamples := make([]int64, 0, repeats)
	candidateSamples := make([]int64, 0, repeats)
	ratios := make([]float64, 0, repeats)
	var err error
	for i := 0; i < repeats; i++ {
		var baseUS, candidateUS int64
		if i%2 == 0 {
			baseUS, err = timeScan(baseline, path)
			if err != nil {
				return 0, 0, 0, err
			}
			candidateUS, err = timeScan(candidate, path)
			if err != nil {
				return 0, 0, 0, err
			}
		} else {
			candidateUS, err = timeScan(candidate, path)
			if err != nil {
				return 0, 0, 0, err
			}
			baseUS, err = timeScan(baseline, path)
			if err != nil {
				return 0, 0, 0, err
			}
		}
		baselineSamples = append(baselineSamples, baseUS)
		candidateSamples = append(candidateSamples, candidateUS)
		if baseUS > 0 {
			ratios = append(ratios, float64(candidateUS)/float64(baseUS)-1)
		}
	}
	sort.Slice(baselineSamples, func(i, j int) bool { return baselineSamples[i] < baselineSamples[j] })
	sort.Slice(candidateSamples, func(i, j int) bool { return candidateSamples[i] < candidateSamples[j] })
	sort.Float64s(ratios)
	if len(ratios) == 0 {
		return 0, 0, 0, fmt.Errorf("no scan samples")
	}
	ratio := ratios[len(ratios)/2]
	if ratio < 0 {
		ratio = 0
	}
	return baselineSamples[len(baselineSamples)/2], candidateSamples[len(candidateSamples)/2], ratio, nil
}

func timeScan(scan func(string) error, path string) (int64, error) {
	started := time.Now()
	if err := scan(path); err != nil {
		return 0, err
	}
	return time.Since(started).Microseconds(), nil
}

func readCRC(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	buf := make([]byte, 1<<20)
	for {
		n, err := io.ReadFull(f, buf)
		if n > 0 {
			_ = format.CRC(buf[:n])
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func stressCache(path string, limit int64) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	cache := tailfile.NewPageCache(limit, f.ReadAt)
	if info.Size() == 0 {
		return 0, nil
	}
	buf := make([]byte, 32<<10)
	pages := (info.Size() + (64 << 10) - 1) / (64 << 10)
	for round := 0; round < 4; round++ {
		for page := int64(0); page < pages; page++ {
			off := page * (64 << 10)
			if _, err := cache.ReadAt(buf, off); err != nil {
				if err == io.EOF {
					break
				}
				return 0, err
			}
		}
	}
	_, peak, _, _ := cache.Stats()
	return peak, nil
}

func writeReport(path string, report benchReport) error {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(report); err != nil {
		return err
	}
	return os.WriteFile(path, buf.Bytes(), 0o644)
}

func buildCases(base []byte, records []tailfile.Record) []corruptionCase {
	size := int64(len(base))
	last := records[len(records)-1]
	lastStart := int64(last.Start)
	frameLen := int64(last.FrameLen)
	expectedSeq := uint64(len(records))
	var cases []corruptionCase

	for i := 0; i < 40; i++ {
		offset := int64(1) + int64(i)*(frameLen-2)/40
		cut := lastStart + offset
		if cut <= lastStart || cut >= size {
			continue
		}
		cases = append(cases, corruptionCase{
			class:  tailfile.TailHalfWritten,
			offset: lastStart,
			length: cut - lastStart,
			write: func(path string) error {
				return writeParts(path, base[:cut])
			},
		})
	}

	padSizes := []int64{1, 7, 63, 64, 511, 512, 4095, 4096, 65535, 65536}
	for _, pad := range padSizes {
		padding := make([]byte, pad)
		cases = append(cases, corruptionCase{
			class:  tailfile.TailStale,
			offset: size,
			length: pad,
			write: func(path string) error {
				return writeParts(path, base, padding)
			},
		})
	}

	for i := 0; i < 10; i++ {
		record := records[(i*37+3)%len(records)]
		trailer := append([]byte(nil), base[int64(record.End)-format.TrailerSize:int64(record.End)]...)
		cases = append(cases, corruptionCase{
			class:  tailfile.TailStale,
			offset: size,
			length: int64(len(trailer)),
			write: func(path string) error {
				return writeParts(path, base, trailer)
			},
		})
	}

	for i := 0; i < 10; i++ {
		record := records[(i*53+7)%len(records)]
		frame := append([]byte(nil), base[int64(record.Start):int64(record.End)]...)
		cases = append(cases, corruptionCase{
			class:  tailfile.TailStale,
			offset: size,
			length: int64(len(frame)),
			write: func(path string) error {
				return writeParts(path, base, frame)
			},
		})
	}

	for i := 0; i < 10; i++ {
		record := records[(i*29+5)%len(records)]
		trailer := append([]byte(nil), base[int64(record.End)-format.TrailerSize:int64(record.End)]...)
		trailer[36+(i%4)] ^= byte(0x80 + i)
		cases = append(cases, corruptionCase{
			class:  tailfile.TailForged,
			offset: size,
			length: int64(len(trailer)),
			write: func(path string) error {
				return writeParts(path, base, trailer)
			},
		})
	}

	for i := 0; i < 10; i++ {
		trailer := format.EncodeTrailer(format.Trailer{
			Seq:          expectedSeq + uint64(i) + 1,
			RecordLen:    uint64(format.MinFrameSize + 128 + i),
			RecordStart:  uint64(size),
			FileEnd:      uint64(size) + uint64(format.MinFrameSize+128+i),
			PayloadCRC32: format.CRC([]byte{byte(i)}),
		})
		cases = append(cases, corruptionCase{
			class:  tailfile.TailForged,
			offset: size,
			length: int64(len(trailer)),
			write: func(path string) error {
				return writeParts(path, base, trailer)
			},
		})
	}

	noiseSizes := []int64{8, 16, 47, 48, 255, 256, 1024, 4096, 8192, 65536}
	for _, noiseSize := range noiseSizes {
		noise := make([]byte, noiseSize)
		for i := range noise {
			noise[i] = byte(0xde + i*13)
		}
		cases = append(cases, corruptionCase{
			class:  tailfile.TailForged,
			offset: size,
			length: noiseSize,
			write: func(path string) error {
				return writeParts(path, base, noise)
			},
		})
	}
	return cases
}

type classCount struct {
	cases   int
	matched int
}

func evaluateCases(cases []corruptionCase, path string) (int, map[tailfile.TailClass]classCount, error) {
	matched := 0
	byClass := make(map[tailfile.TailClass]classCount)
	for _, item := range cases {
		count := byClass[item.class]
		count.cases++
		if err := item.write(path); err != nil {
			return matched, byClass, err
		}
		report, err := tailfile.Verify(path, tailfile.Options{})
		if err != nil {
			return matched, byClass, err
		}
		if report.Error != nil && report.Error.Class == item.class &&
			report.Error.Offset == item.offset && report.Error.Length == item.length {
			matched++
			count.matched++
		}
		byClass[item.class] = count
	}
	return matched, byClass, nil
}

func writeParts(path string, parts ...[]byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	for _, part := range parts {
		if len(part) == 0 {
			continue
		}
		if _, err := f.Write(part); err != nil {
			_ = f.Close()
			return err
		}
	}
	return f.Close()
}
