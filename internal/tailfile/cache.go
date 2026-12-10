package tailfile

import (
	"container/list"
	"errors"
	"fmt"
	"io"
	"sync"
)

const cachePageSize = 64 << 10

type cacheEntry struct {
	page int64
	data []byte
}

type PageCache struct {
	mu       sync.Mutex
	capacity int64
	bytes    int64
	peak     int64
	hits     uint64
	misses   uint64
	entries  map[int64]*list.Element
	lru      *list.List
	readAt   func([]byte, int64) (int, error)
}

func NewPageCache(capacity int64, readAt func([]byte, int64) (int, error)) *PageCache {
	if capacity > MaxCacheBytes {
		capacity = MaxCacheBytes
	}
	if capacity < 0 {
		capacity = 0
	}
	return &PageCache{
		capacity: capacity,
		entries:  make(map[int64]*list.Element),
		lru:      list.New(),
		readAt:   readAt,
	}
}

func (c *PageCache) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, fmt.Errorf("negative offset %d", off)
	}
	if len(p) == 0 {
		return 0, nil
	}
	total := 0
	for total < len(p) {
		page := (off + int64(total)) / cachePageSize
		inPage := int((off + int64(total)) % cachePageSize)
		want := len(p) - total
		if want > cachePageSize-inPage {
			want = cachePageSize - inPage
		}
		data, err := c.page(page)
		if err != nil {
			if total > 0 && errors.Is(err, io.EOF) {
				return total, nil
			}
			return total, err
		}
		if inPage >= len(data) {
			return total, io.EOF
		}
		n := copy(p[total:total+want], data[inPage:])
		total += n
		if n < want {
			return total, io.EOF
		}
	}
	return total, nil
}

func (c *PageCache) page(page int64) ([]byte, error) {
	c.mu.Lock()
	if elem, ok := c.entries[page]; ok {
		c.hits++
		c.lru.MoveToFront(elem)
		data := elem.Value.(*cacheEntry).data
		c.mu.Unlock()
		return data, nil
	}
	capacity := c.capacity
	readAt := c.readAt
	c.misses++
	c.mu.Unlock()

	data := make([]byte, cachePageSize)
	n, err := readAt(data, page*cachePageSize)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if n < 0 || n > len(data) {
		return nil, fmt.Errorf("invalid read count %d", n)
	}
	data = data[:n]
	if n == 0 && err == nil {
		err = io.EOF
	}
	if n > 0 && errors.Is(err, io.EOF) {
		err = nil
	}
	if capacity < int64(len(data)) || len(data) == 0 {
		return data, err
	}

	c.mu.Lock()
	if elem, ok := c.entries[page]; ok {
		c.lru.MoveToFront(elem)
		c.hits++
		data = elem.Value.(*cacheEntry).data
		c.mu.Unlock()
		return data, nil
	}
	for c.bytes+int64(len(data)) > c.capacity && c.lru.Len() > 0 {
		c.evictOldest()
	}
	if c.bytes+int64(len(data)) <= c.capacity {
		elem := c.lru.PushFront(&cacheEntry{page: page, data: data})
		c.entries[page] = elem
		c.bytes += int64(len(data))
		if c.bytes > c.peak {
			c.peak = c.bytes
		}
	}
	c.mu.Unlock()
	return data, err
}

func (c *PageCache) evictOldest() {
	elem := c.lru.Back()
	if elem == nil {
		return
	}
	c.lru.Remove(elem)
	entry := elem.Value.(*cacheEntry)
	delete(c.entries, entry.page)
	c.bytes -= int64(len(entry.data))
}

func (c *PageCache) Stats() (bytes, peak int64, hits, misses uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.bytes, c.peak, c.hits, c.misses
}
