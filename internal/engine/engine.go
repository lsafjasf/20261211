package engine

// Config tunes the engine and the simulated hardware model.
type Config struct {
	NumBlocks     int   // total blocks in the store
	RecordsPerBlk int   // records per block
	RecordSize    int   // bytes per record
	CacheBudget   int64 // hard cache memory cap (bytes)
	Policy        PrefetchPolicy
	FixedDepth    int     // depth for PolicyFixed
	MaxDepth      int     // adaptive depth ceiling
	HotFraction   float64 // fraction of blocks pinned in TierMem
	CompactEvery  int     // promote one block per N reads (compaction load)
}

func DefaultConfig() Config {
	return Config{
		NumBlocks:     8192, // 8192 * 64 * 128B = 64 MiB of data
		RecordsPerBlk: 64,
		RecordSize:    128,
		CacheBudget:   512 << 20, // 512 MB SLO
		Policy:        PolicyAdaptive,
		FixedDepth:    8,
		MaxDepth:      32,
		HotFraction:   0.05,
		CompactEvery:  16,
	}
}

// Engine is the tiered read path: cache -> tiered store, with an
// adaptive prefetcher and a background compactor.
type Engine struct {
	cfg       Config
	store     *Store
	cache     *BlockCache
	pref      *AdaptivePrefetcher
	reads     uint64
	simTimeMs float64 // accumulated simulated service time
}

func NewEngine(cfg Config) *Engine {
	s := NewStore(cfg.NumBlocks, cfg.RecordsPerBlk, cfg.RecordSize)
	hot := int(float64(cfg.NumBlocks) * cfg.HotFraction)
	for i := 0; i < hot; i++ {
		s.blocks[i].Tier = TierMem
	}
	c := NewBlockCache(cfg.CacheBudget)
	return &Engine{
		cfg:   cfg,
		store: s,
		cache: c,
		pref:  NewPrefetcher(cfg.Policy, cfg.FixedDepth, cfg.MaxDepth, c),
	}
}

// Read serves one record by key and returns its simulated latency (ms).
func (e *Engine) Read(key uint64) float64 {
	blk := key % uint64(e.cfg.NumBlocks)
	e.reads++
	shape := e.pref.Observe(blk)

	var lat float64
	if _, ok := e.cache.Get(blk); ok {
		lat = cacheHitLatencyMs
	} else {
		seq := shape == ShapeSequential
		data, fetchMs := e.store.Fetch(blk, seq)
		lat = fetchMs
		e.cache.Put(blk, data, false)
	}

	// Issue prefetch according to the active policy's current depth.
	depth := e.pref.Depth()
	for i := 1; i <= depth; i++ {
		next := blk + uint64(i)
		if next >= uint64(e.cfg.NumBlocks) || e.cache.Has(next) {
			continue
		}
		// Prefetch runs in the background: its latency is overlapped,
		// not added to this read. Cost is paid only if it proves false.
		data, _ := e.store.Fetch(next, true)
		e.cache.Put(next, data, true)
	}

	// Background compaction: steady compression load.
	if e.cfg.CompactEvery > 0 && e.reads%uint64(e.cfg.CompactEvery) == 0 {
		victim := (e.reads / uint64(e.cfg.CompactEvery)) % uint64(e.cfg.NumBlocks)
		e.store.Promote(victim)
	}

	e.simTimeMs += lat
	return lat
}

// Finish settles end-of-run accounting (unused prefetches count as false).
func (e *Engine) Finish() { e.cache.FlushUnusedPrefetched() }

func (e *Engine) Cache() *BlockCache { return e.cache }
func (e *Engine) Store() *Store      { return e.store }
func (e *Engine) SimTimeMs() float64 { return e.simTimeMs }
func (e *Engine) Shape() Shape       { return e.pref.Shape() }
func (e *Engine) PrefetchDepth() int { return e.pref.Depth() }
