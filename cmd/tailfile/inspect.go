package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"tailfile/internal/tailfile"
)

func runOpen(args []string) error {
	fs := flag.NewFlagSet("open", flag.ContinueOnError)
	path := fs.String("path", "", "input file")
	cacheMB := fs.Int64("cache-mb", 64, "cache limit in MiB (max 128)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *path == "" {
		return fmt.Errorf("--path is required")
	}
	started := time.Now()
	file, openErr := tailfile.Open(*path, tailfile.Options{CacheBytes: *cacheMB << 20})
	elapsed := time.Since(started)
	result := map[string]any{
		"path":              *path,
		"open_us":           elapsed.Microseconds(),
		"healthy":           openErr == nil,
		"cache_limit_bytes": effectiveCacheLimit(*cacheMB << 20),
	}
	if file != nil {
		bytesUsed, peak, hits, misses := file.CacheStats()
		result["size"] = file.Size()
		result["next_seq"] = file.NextSeq()
		result["last_seq"] = file.LastRecord().Seq
		result["cache_bytes"] = bytesUsed
		result["cache_peak"] = peak
		result["cache_hits"] = hits
		result["cache_misses"] = misses
		_ = file.Close()
	}
	if openErr != nil {
		var tailErr *tailfile.TailError
		if errors.As(openErr, &tailErr) {
			result["class"] = tailErr.Class
			result["error_offset"] = tailErr.Offset
			result["error_length"] = tailErr.Length
			result["reason"] = tailErr.Reason
			result["recovered_end"] = tailErr.RecoveredEnd
		} else {
			result["error"] = openErr.Error()
		}
	}
	if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
		return err
	}
	if openErr != nil {
		return openErr
	}
	return nil
}

func runVerify(args []string) error {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	path := fs.String("path", "", "input file")
	cacheMB := fs.Int64("cache-mb", 64, "cache limit in MiB (max 128)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *path == "" {
		return fmt.Errorf("--path is required")
	}
	report, err := tailfile.Verify(*path, tailfile.Options{CacheBytes: *cacheMB << 20})
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(report); err != nil {
		return err
	}
	if !report.Healthy {
		return fmt.Errorf("file is not healthy: %s", report.Error)
	}
	return nil
}

func minInt64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

func effectiveCacheLimit(limit int64) int64 {
	if limit <= 0 {
		limit = tailfile.DefaultCacheBytes
	}
	return minInt64(limit, tailfile.MaxCacheBytes)
}
