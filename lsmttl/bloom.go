package lsmttl

import (
	"encoding/binary"
	"hash/fnv"
	"math"
)

// BloomFilter 简单位图布隆过滤器,k 个哈希由双哈希生成。
type BloomFilter struct {
	bits []uint64
	k    int
}

func NewBloomFilter(n int, fpRate float64) *BloomFilter {
	if n <= 0 {
		n = 1
	}
	m := int(math.Ceil(-float64(n) * math.Log(fpRate) / (math.Ln2 * math.Ln2)))
	k := int(math.Ceil(math.Ln2 * float64(m) / float64(n)))
	if k < 1 {
		k = 1
	}
	return &BloomFilter{bits: make([]uint64, (m+63)/64), k: k}
}

func (b *BloomFilter) m() int { return len(b.bits) * 64 }

func (b *BloomFilter) hashes(key []byte) (uint64, uint64) {
	h := fnv.New64a()
	h.Write(key)
	h1 := h.Sum64()
	h.Write([]byte{0x9e})
	h2 := h.Sum64() | 1
	return h1, h2
}

func (b *BloomFilter) Add(key []byte) {
	h1, h2 := b.hashes(key)
	for i := 0; i < b.k; i++ {
		pos := (h1 + uint64(i)*h2) % uint64(b.m())
		b.bits[pos/64] |= 1 << (pos % 64)
	}
}

func (b *BloomFilter) MayContain(key []byte) bool {
	h1, h2 := b.hashes(key)
	for i := 0; i < b.k; i++ {
		pos := (h1 + uint64(i)*h2) % uint64(b.m())
		if b.bits[pos/64]&(1<<(pos%64)) == 0 {
			return false
		}
	}
	return true
}

func (b *BloomFilter) marshal() []byte {
	buf := make([]byte, 4+8*len(b.bits))
	binary.LittleEndian.PutUint32(buf[0:4], uint32(b.k))
	for i, w := range b.bits {
		binary.LittleEndian.PutUint64(buf[4+8*i:], w)
	}
	return buf
}

func unmarshalBloom(buf []byte) *BloomFilter {
	k := binary.LittleEndian.Uint32(buf[0:4])
	words := (len(buf) - 4) / 8
	bits := make([]uint64, words)
	for i := 0; i < words; i++ {
		bits[i] = binary.LittleEndian.Uint64(buf[4+8*i:])
	}
	return &BloomFilter{bits: bits, k: int(k)}
}
