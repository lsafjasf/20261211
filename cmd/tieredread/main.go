package main

import (
	"flag"
	"fmt"
	"os"

	"tieredread/internal/engine"
)

func printResult(r engine.WorkloadResult) {
	fmt.Printf("  %-16s n=%-7d p50=%7.3fms p99=%7.3fms qps=%10.0f "+
		"cachePeak=%6.1fMB falsePref=%5.2f%% compress=%7.1fMB/s shape=%s\n",
		r.Name, r.Queries, r.P50Ms, r.P99Ms, r.ThroughputQPS,
		float64(r.CachePeakBytes)/(1024*1024), r.FalsePrefRate*100,
		r.CompressMBps, r.FinalShape)
}

func run(cfg engine.Config, label string) (point, scan, mixed engine.WorkloadResult) {
	fmt.Printf("%s (policy=%v):\n", label, cfg.Policy)
	point, scan, mixed = engine.RunBenchmark(cfg)
	printResult(point)
	printResult(scan)
	printResult(mixed)
	fmt.Println()
	return
}

func main() {
	policyFlag := flag.String("policy", "adaptive", "off|fixed|adaptive")
	flag.Parse()

	cfg := engine.DefaultConfig()
	switch *policyFlag {
	case "off":
		cfg.Policy = engine.PolicyOff
	case "fixed":
		cfg.Policy = engine.PolicyFixed
	case "adaptive":
		cfg.Policy = engine.PolicyAdaptive
	default:
		fmt.Fprintln(os.Stderr, "unknown policy:", *policyFlag)
		os.Exit(2)
	}

	if cfg.Policy != engine.PolicyAdaptive {
		run(cfg, "run")
		return
	}

	// Full SLO evaluation: baseline (prefetch off) vs adaptive.
	baseCfg := cfg
	baseCfg.Policy = engine.PolicyOff
	bp, bs, bm := run(baseCfg, "baseline")

	ap, as, am := run(cfg, "adaptive")

	ok := engine.CheckSLOs(
		struct{ Point, Scan, Mixed engine.WorkloadResult }{bp, bs, bm},
		struct{ Point, Scan, Mixed engine.WorkloadResult }{ap, as, am},
	)
	if !ok {
		os.Exit(1)
	}
}
