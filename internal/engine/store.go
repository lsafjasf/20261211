package engine

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"hash/crc32"
	"time"
)

// Tier identifies which storage layer a block currently lives in.
type Tier int

const (
	TierMem Tier = iota // hot, uncompressed, ~0.1ms
	TierCompressed      // warm, compressed blocks, pay decompress CPU
	TierDisk            // cold, simulated disk latency
)

// Simulated latency model (milliseconds).
const (
	memLatencyMs      = 0.1
	diskRandomMs      = 6.0
	diskSequentialMs  = 0.8
	cacheHitLatencyMs = 0.05
)

// recordGen produces deterministic pseudo-random record payloads so that
// compression does real CPU work on realistic, low-entropy-ish data.
func recordPayload(key uint64, size int) []byte {
	buf := make([]byte, size)
	x := key*0x9E3779B97F4A7C15 + 0xD1B54A32D192ED03
	for i := 0; i < size; i += 8 {
		x ^= x << 13
		x ^= x >> 7
		x ^= x << 17
		binary.LittleEndian.PutUint64(buf[i:], x)
	}
	return buf
}

// Block is RecordsPerBlock records packed contiguously.
type Block struct {
	ID   uint64
	Raw  []byte // uncompressed payload
	Z    []byte // compressed payload (valid when in TierCompressed)
	Tier Tier
}

// Store is the tiered backing store. It owns all blocks and models
// per-tier access latency. Latency is returned (not slept) so benchmarks
// run fast while still accounting service time.
type Store struct {
	blocks           []Block
	recordsPerBlk    int
	recordSize       int
	CompressBytes    uint64  // total bytes fed through the compressor
	CompressWallMs   float64 // real wall time inside the compressor
	DecompressWallMs float64 // real wall time inside the decompressor
}

func NewStore(numBlocks int, recordsPerBlk, recordSize int) *Store {
	s := &Store{
		blocks:        make([]Block, numBlocks),
		recordsPerBlk: recordsPerBlk,
		recordSize:    recordSize,
	}
	blkBytes := recordsPerBlk * recordSize
	for i := range s.blocks {
		raw := make([]byte, 0, blkBytes)
		base := uint64(i) * uint64(recordsPerBlk)
		for r := 0; r < recordsPerBlk; r++ {
			raw = append(raw, recordPayload(base+uint64(r), recordSize)...)
		}
		s.blocks[i] = Block{ID: uint64(i), Raw: raw, Tier: TierDisk}
	}
	return s
}

func (s *Store) NumBlocks() int { return len(s.blocks) }

// Promote moves a block to the compressed tier, doing real compression.
// Used by the compactor; its CPU cost feeds the compression-throughput SLO.
func (s *Store) Promote(id uint64) {
	b := &s.blocks[id]
	if b.Tier != TierDisk {
		return
	}
	start := time.Now()
	var buf bytes.Buffer
	w, _ := flate.NewWriter(&buf, flate.BestSpeed)
	w.Write(b.Raw)
	w.Close()
	s.CompressWallMs += float64(time.Since(start)) / float64(time.Millisecond)
	b.Z = buf.Bytes()
	b.Tier = TierCompressed
	s.CompressBytes += uint64(len(b.Raw))
}

// CodecWallMs returns the total real CPU time spent in the compression
// path (compaction + read-path decompression). Prefetch overhead shows
// up here, which is exactly what the 15% SLO bounds.
func (s *Store) CodecWallMs() float64 {
	return s.CompressWallMs + s.DecompressWallMs
}

// Fetch returns the block payload plus the simulated+real latency (ms)
// that this fetch would cost. sequential hints the disk latency model.
func (s *Store) Fetch(id uint64, sequential bool) ([]byte, float64) {
	b := &s.blocks[id]
	switch b.Tier {
	case TierMem:
		return b.Raw, memLatencyMs
	case TierCompressed:
		start := time.Now()
		r := flate.NewReader(bytes.NewReader(b.Z))
		out := make([]byte, 0, len(b.Raw))
		buf := make([]byte, 32<<10)
		for {
			n, err := r.Read(buf)
			out = append(out, buf[:n]...)
			if err != nil {
				break
			}
		}
		r.Close()
		ms := float64(time.Since(start)) / float64(time.Millisecond)
		s.DecompressWallMs += ms
		if crc32.ChecksumIEEE(out) == 0 { // keep the work observable
			return out, ms + 0.001
		}
		return out, ms
	default: // TierDisk
		if sequential {
			return b.Raw, diskSequentialMs
		}
		return b.Raw, diskRandomMs
	}
}
