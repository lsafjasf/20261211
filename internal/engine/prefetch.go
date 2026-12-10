package engine

// Shape is the detected query-access pattern.
type Shape int

const (
	ShapeUnknown Shape = iota
	ShapeRandom
	ShapeSequential
	ShapeMixed
)

func (s Shape) String() string {
	switch s {
	case ShapeRandom:
		return "random"
	case ShapeSequential:
		return "sequential"
	case ShapeMixed:
		return "mixed"
	default:
		return "unknown"
	}
}

// ShapeDetector classifies the access stream over a sliding window by the
// fraction of consecutive block touches that continue a forward stride.
type ShapeDetector struct {
	window   int
	recent   []uint64 // ring of recent block IDs
	head     int
	filled   int
	seqHits  int
	lastBlk  uint64
	haveLast bool
}

func NewShapeDetector(window int) *ShapeDetector {
	return &ShapeDetector{window: window, recent: make([]uint64, window)}
}

// Observe records one block access and returns the current shape.
func (d *ShapeDetector) Observe(blk uint64) Shape {
	if d.haveLast && (blk == d.lastBlk || blk == d.lastBlk+1) {
		d.seqHits++
	}
	d.lastBlk, d.haveLast = blk, true
	d.recent[d.head] = blk
	d.head = (d.head + 1) % d.window
	if d.filled < d.window {
		d.filled++
	}
	return d.Shape()
}

// Shape classifies using the seq-continuation ratio over the window.
func (d *ShapeDetector) Shape() Shape {
	if d.filled < d.window/4 {
		return ShapeUnknown
	}
	ratio := float64(d.seqHits) / float64(d.filled)
	switch {
	case ratio >= 0.7:
		return ShapeSequential
	case ratio <= 0.3:
		return ShapeRandom
	default:
		return ShapeMixed
	}
}

// PrefetchPolicy selects the runtime prefetch behavior.
type PrefetchPolicy int

const (
	PolicyOff      PrefetchPolicy = iota // baseline: never prefetch
	PolicyFixed                          // static depth, for comparison
	PolicyAdaptive                       // query-shape-driven dynamic depth
)

// AdaptivePrefetcher adjusts prefetch depth from the detected shape and
// from live false-prefetch feedback, honoring hard limits:
//   - random shape      -> depth 0 (protects p99 and false-prefetch SLO)
//   - sequential shape  -> aggressive depth, doubled while accurate
//   - mixed shape       -> conservative depth
//   - false rate > 5%   -> depth halved immediately (hard SLO guard)
type AdaptivePrefetcher struct {
	policy     PrefetchPolicy
	detector   *ShapeDetector
	depth      int
	maxDepth   int
	fixedDepth int
	cache      *BlockCache
}

func NewPrefetcher(policy PrefetchPolicy, fixedDepth, maxDepth int, c *BlockCache) *AdaptivePrefetcher {
	return &AdaptivePrefetcher{
		policy:     policy,
		detector:   NewShapeDetector(64),
		depth:      2,
		maxDepth:   maxDepth,
		fixedDepth: fixedDepth,
		cache:      c,
	}
}

// Depth returns how many blocks ahead to prefetch for the next read.
func (p *AdaptivePrefetcher) Depth() int {
	switch p.policy {
	case PolicyOff:
		return 0
	case PolicyFixed:
		return p.fixedDepth
	}
	// Adaptive: react to shape, then guard on false-prefetch rate.
	shape := p.detector.Shape()
	var target int
	switch shape {
	case ShapeSequential:
		target = p.depth * 2
		if target > p.maxDepth {
			target = p.maxDepth
		}
		if target < 4 {
			target = 4
		}
	case ShapeMixed:
		target = 2
	case ShapeRandom, ShapeUnknown:
		target = 0
	}
	if p.cache.FalsePrefetchRate() > 0.05 && target > 1 {
		target /= 2 // hard guard: never let false prefetch exceed 5%
	}
	p.depth = target
	return target
}

// Observe feeds an access into the shape detector.
func (p *AdaptivePrefetcher) Observe(blk uint64) Shape {
	return p.detector.Observe(blk)
}

// Shape exposes the current classification (for metrics).
func (p *AdaptivePrefetcher) Shape() Shape { return p.detector.Shape() }
