package main

import (
	"flag"
	"fmt"
	"os"
	"time"
)

func main() {
	output := flag.String("output", "artifacts/acceptance-report.json", "acceptance report path")
	targetMiB := flag.Int("target-mib", 8, "generated font target size in MiB")
	flag.Parse()

	report, err := runAcceptance(*targetMiB << 20)
	if err != nil {
		fmt.Fprintln(os.Stderr, "glyphbench:", err)
		os.Exit(1)
	}
	if err := writeReport(*output, report); err != nil {
		fmt.Fprintln(os.Stderr, "glyphbench:", err)
		os.Exit(1)
	}
	fmt.Printf("PASS=%v restored=%.2f%% invalid-rejected=%.2f%% cross-spill=%d load=%s rss=%s throughput=%.2f%%\n",
		report.Pass, report.Legal.Rate*100, report.InvalidIndex.Rate*100,
		report.CrossGlyph.Violations, formattedDuration(time.Duration(report.Load.LoadSeconds*float64(time.Second))),
		humanBytes(report.Memory.PeakBytes), report.Throughput.Retention*100)
	if !report.Pass {
		os.Exit(1)
	}
}

func humanBytes(n uint64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}
