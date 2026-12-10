package engine

import "container/list"

// cacheEntry is one cached block.
type cacheEntry struct {
	id         uint64
	data       []byte
	size       int
	prefetched bool // inserted by the prefetcher
	used       bool // served at least one read
}

// BlockCache is a byte-budgeted LRU cache. It enforces the 512 MB SLO
// hard: Put evicts until the budget holds.
type BlockCache struct {
	budget   int64
	usedByte int64
	peakByte int64
	ll       *list.List
	items    map[uint64]*list.Element

	Hits   uint64
	Misses uint64

	// False-prefetch accounting.
	Prefetched   uint64 // blocks inserted by prefetcher
	FalsePrefetch uint64 // prefetched blocks evicted/invalidated unused
}

func NewBlockCache(budget int64) *BlockCache {
	return &BlockCache{
		budget: budget,
		ll:     list.New(),
		items:  make(map[uint64]*list.Element),
	}
}

func (c *BlockCache) UsedBytes() int64 { return c.usedByte }
func (c *BlockCache) PeakBytes() int64 { return c.peakByte }

// Get returns the block if present, marking it used.
func (c *BlockCache) Get(id uint64) ([]byte, bool) {
	if el, ok := c.items[id]; ok {
		e := el.Value.(*cacheEntry)
		e.used = true
		c.ll.MoveToFront(el)
		c.Hits++
		return e.data, true
	}
	c.Misses++
	return nil, false
}

// Has reports presence without touching recency or stats.
func (c *BlockCache) Has(id uint64) bool {
	_, ok := c.items[id]
	return ok
}

// Put inserts a block. prefetched marks speculative inserts.
func (c *BlockCache) Put(id uint64, data []byte, prefetched bool) {
	if el, ok := c.items[id]; ok {
		e := el.Value.(*cacheEntry)
		if prefetched {
			e.prefetched = true
		}
		c.ll.MoveToFront(el)
		return
	}
	e := &cacheEntry{id: id, data: data, size: len(data), prefetched: prefetched}
	el := c.ll.PushFront(e)
	c.items[id] = el
	c.usedByte += int64(e.size)
	if prefetched {
		c.Prefetched++
	}
	if c.usedByte > c.peakByte {
		c.peakByte = c.usedByte
	}
	c.evict()
}

func (c *BlockCache) evict() {
	for c.usedByte > c.budget {
		el := c.ll.Back()
		if el == nil {
			return
		}
		c.remove(el)
	}
}

func (c *BlockCache) remove(el *list.Element) {
	e := el.Value.(*cacheEntry)
	if e.prefetched && !e.used {
		c.FalsePrefetch++
	}
	delete(c.items, e.id)
	c.ll.Remove(el)
	c.usedByte -= int64(e.size)
}

// FlushUnusedPrefetched counts still-cached, never-used prefetched blocks
// as false at the end of a run.
func (c *BlockCache) FlushUnusedPrefetched() {
	for el := c.ll.Back(); el != nil; {
		prev := el.Prev()
		e := el.Value.(*cacheEntry)
		if e.prefetched && !e.used {
			c.remove(el)
		}
		el = prev
	}
}

// FalsePrefetchRate is false / total prefetched (0 when nothing prefetched).
func (c *BlockCache) FalsePrefetchRate() float64 {
	if c.Prefetched == 0 {
		return 0
	}
	return float64(c.FalsePrefetch) / float64(c.Prefetched)
}
