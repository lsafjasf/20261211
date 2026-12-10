package tailfile

import (
	"fmt"

	"tailfile/internal/format"
)

const (
	DefaultMaxPayload = 16 << 20
	HardMaxPayload    = 64 << 20
	DefaultCacheBytes = 64 << 20
	MaxCacheBytes     = 128 << 20
	DefaultScanChunk  = 1 << 20
)

type Options struct {
	MaxPayload     uint64
	CacheBytes     int64
	SyncEveryWrite bool
}

func (o Options) normalized() Options {
	if o.MaxPayload == 0 {
		o.MaxPayload = DefaultMaxPayload
	}
	if o.MaxPayload > HardMaxPayload {
		o.MaxPayload = HardMaxPayload
	}
	if o.CacheBytes <= 0 {
		o.CacheBytes = DefaultCacheBytes
	}
	if o.CacheBytes > MaxCacheBytes {
		o.CacheBytes = MaxCacheBytes
	}
	return o
}

type Record struct {
	Seq        uint64 `json:"seq"`
	Start      uint64 `json:"start"`
	PayloadLen uint64 `json:"payload_len"`
	FrameLen   uint64 `json:"frame_len"`
	End        uint64 `json:"end"`
	CRC32C     uint32 `json:"crc32c"`
}

type TailClass string

const (
	TailHealthy     TailClass = "healthy"
	TailHalfWritten TailClass = "half-written"
	TailStale       TailClass = "stale"
	TailForged      TailClass = "forged"
	TailRecordBad   TailClass = "record-corrupt"
	TailHeaderBad   TailClass = "header-corrupt"
)

type Span struct {
	Class  TailClass `json:"class"`
	Offset int64     `json:"offset"`
	Length int64     `json:"length"`
}

type TailError struct {
	Class        TailClass `json:"class"`
	Offset       int64     `json:"offset"`
	Length       int64     `json:"length"`
	Reason       string    `json:"reason"`
	RecoveredEnd int64     `json:"recovered_end"`
	LastSeq      uint64    `json:"last_seq"`
	HasLast      bool      `json:"-"`
}

func (e *TailError) Error() string {
	return fmt.Sprintf("%s tail at offset %d (length %d): %s",
		e.Class, e.Offset, e.Length, e.Reason)
}

func (e *TailError) Span() Span {
	return Span{Class: e.Class, Offset: e.Offset, Length: e.Length}
}

type Report struct {
	Path          string     `json:"path"`
	Size          int64      `json:"size"`
	Healthy       bool       `json:"healthy"`
	Records       uint64     `json:"records"`
	ValidBytes    int64      `json:"valid_bytes"`
	LastSeq       uint64     `json:"last_seq"`
	LastEnd       int64      `json:"last_end"`
	Error         *TailError `json:"error,omitempty"`
	Spans         []Span     `json:"spans,omitempty"`
	CacheBytes    int64      `json:"cache_bytes"`
	CachePeak     int64      `json:"cache_peak"`
	CacheHits     uint64     `json:"cache_hits"`
	CacheMisses   uint64     `json:"cache_misses"`
	ScanBytes     int64      `json:"scan_bytes"`
	ElapsedMicros int64      `json:"elapsed_us"`
}

func frameEnd(start, payloadLen uint64) (uint64, bool) {
	if start > ^uint64(0)-format.MinFrameSize-payloadLen {
		return 0, false
	}
	return start + format.MinFrameSize + payloadLen, true
}
