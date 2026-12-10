package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"time"

	"walmap/internal/corruptmap"
	"walmap/internal/model"
)

func runMap(args []string) error {
	fs := flag.NewFlagSet("map", flag.ContinueOnError)
	dir := fs.String("dir", "./wal", "WAL directory")
	out := fs.String("out", "corruption-map.json", "report JSON path or - for stdout")
	deadline := fs.Duration("deadline", 5*time.Second, "report deadline")
	memoryMB := fs.Int("memory", 256, "soft Go memory limit in MiB")
	maxGroups := fs.Int("max-groups", 2_000_000, "maximum groups retained in the map")
	requireExact := fs.Bool("require-exact", true, "fail when any byte is unattributed")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *memoryMB > 0 {
		debug.SetMemoryLimit(int64(*memoryMB) << 20)
	}
	started := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), *deadline)
	defer cancel()
	report, err := corruptmap.Scan(ctx, *dir, corruptmap.Options{
		MaxGroups: *maxGroups,
	})
	if err != nil {
		return err
	}
	if err := writeReport(*out, report); err != nil {
		return err
	}
	elapsed := time.Since(started)
	if elapsed > *deadline {
		return fmt.Errorf("report deadline exceeded: %s > %s", elapsed, *deadline)
	}
	if *requireExact && !report.Summary.Exact {
		return fmt.Errorf("corruption map is not exact: unknown_bytes=%d unknown_groups=%d",
			report.Summary.UnattributedBytes, report.Summary.UnknownGroups)
	}
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	fmt.Fprintf(os.Stderr, "segments=%d/%d groups=%d healthy_tx=%d corrupt_tx=%d unknown_bytes=%d exact=%v elapsed=%s heap=%dMiB\n",
		report.Summary.HealthySegments, report.Summary.SegmentCount,
		report.Summary.GroupCount, report.Summary.HealthyTransactions,
		report.Summary.CorruptTransactions, report.Summary.UnattributedBytes,
		report.Summary.Exact, elapsed.Round(time.Millisecond), mem.HeapAlloc>>20)
	return nil
}

func writeReport(path string, report *model.Report) error {
	if path == "-" {
		return model.WriteReport(os.Stdout, report)
	}
	tmp := path + ".tmp"
	file, err := os.Create(tmp)
	if err != nil {
		return err
	}
	err = model.WriteReport(file, report)
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}
