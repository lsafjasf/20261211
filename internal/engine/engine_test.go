package engine

import "testing"

func testConfig() Config {
	cfg := DefaultConfig()
	cfg.NumBlocks = 1024
	return cfg
}

func TestShapeDetector(t *testing.T) {
	d := NewShapeDetector(64)
	for i := 0; i < 64; i++ {
		d.Observe(uint64(i)) // pure sequential
	}
	if got := d.Shape(); got != ShapeSequential {
		t.Fatalf("sequential stream classified as %v", got)
	}

	d2 := NewShapeDetector(64)
	x := uint64(12345)
	for i := 0; i < 64; i++ {
		x ^= x << 13
		x ^= x >> 7
		x ^= x << 17
		d2.Observe(x % 4096) // random jumps
	}
	if got := d2.Shape(); got == ShapeSequential {
		t.Fatalf("random stream misclassified as sequential")
	}
}

func TestCacheBudgetEnforced(t *testing.T) {
	c := NewBlockCache(1 << 20) // 1 MB
	blk := make([]byte, 64<<10)
	for i := uint64(0); i < 100; i++ {
		c.Put(i, blk, false)
	}
	if c.UsedBytes() > 1<<20 {
		t.Fatalf("budget exceeded: %d bytes", c.UsedBytes())
	}
}

func TestFalsePrefetchAccounting(t *testing.T) {
	c := NewBlockCache(128 << 10) // fits exactly 2 blocks
	blk := make([]byte, 64<<10)
	c.Put(1, blk, true)
	c.Put(2, blk, true)
	c.Put(3, blk, true) // evicts block 1 unused -> false
	if c.FalsePrefetch != 1 {
		t.Fatalf("want 1 false prefetch, got %d", c.FalsePrefetch)
	}
	c.Get(2) // block 2 becomes used
	c.Put(4, blk, true) // evicts block 3 unused -> false
	c.FlushUnusedPrefetched()
	if got := c.FalsePrefetchRate(); got <= 0 || got > 1 {
		t.Fatalf("implausible false rate %v", got)
	}
}

func TestRandomShapeDisablesPrefetch(t *testing.T) {
	cfg := testConfig()
	e := NewEngine(cfg)
	keys := RandomPointKeys(2000, cfg.NumBlocks, cfg.RecordsPerBlk, 99)
	for _, k := range keys {
		e.Read(k)
	}
	e.Finish()
	if e.Cache().Prefetched != 0 {
		t.Fatalf("random workload prefetched %d blocks", e.Cache().Prefetched)
	}
}

func TestSequentialScanPrefetchHelps(t *testing.T) {
	cfg := testConfig()

	base := NewEngine(cfg)
	base.cfg.Policy = PolicyOff
	base.pref.policy = PolicyOff
	for _, k := range SequentialKeys(cfg.NumBlocks * cfg.RecordsPerBlk) {
		base.Read(k)
	}

	adapt := NewEngine(cfg)
	for _, k := range SequentialKeys(cfg.NumBlocks * cfg.RecordsPerBlk) {
		adapt.Read(k)
	}
	adapt.Finish()

	if adapt.SimTimeMs() >= base.SimTimeMs() {
		t.Fatalf("adaptive not faster: %.1fms vs baseline %.1fms",
			adapt.SimTimeMs(), base.SimTimeMs())
	}
	if rate := adapt.Cache().FalsePrefetchRate(); rate > SLOFalsePrefetchMax {
		t.Fatalf("false prefetch %.2f pct exceeds SLO", rate*100)
	}
}

func TestSLOsEndToEnd(t *testing.T) {
	// Use the full-size config: the compression-throughput SLO is a
	// wall-clock ratio and is too noisy on tiny datasets.
	cfg := DefaultConfig()
	baseCfg := cfg
	baseCfg.Policy = PolicyOff

	_, bs, _ := RunBenchmark(baseCfg)
	ap, as, am := RunBenchmark(cfg)

	if ap.P99Ms > SLOPointP99Ms {
		t.Errorf("point p99 %.2fms > 80ms", ap.P99Ms)
	}
	if as.ThroughputQPS < SLOScanThroughput*bs.ThroughputQPS {
		t.Errorf("scan throughput %.0f below 95 pct of baseline %.0f",
			as.ThroughputQPS, bs.ThroughputQPS)
	}
	for _, r := range []WorkloadResult{ap, as, am} {
		if r.CachePeakBytes > SLOCacheBytes {
			t.Errorf("%s cache peak %d > 512MB", r.Name, r.CachePeakBytes)
		}
		if r.FalsePrefRate > SLOFalsePrefetchMax {
			t.Errorf("%s false prefetch %.2f pct > 5 pct", r.Name, r.FalsePrefRate*100)
		}
	}
	if drop := 1 - as.CompressMBps/bs.CompressMBps; drop > SLOCompressDrop {
		t.Errorf("compression drop %.1f pct > 15 pct", drop*100)
	}
}
