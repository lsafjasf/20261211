package tsbucket

import (
	"encoding/binary"
	"hash/crc32"
)

// putHeader serializes the 25-byte big-endian fixed header into dst, which
// must have at least HeaderSize bytes available.
func putHeader(dst []byte, h header) {
	dst[0] = Magic0
	dst[1] = Magic1
	dst[2] = Magic2
	dst[3] = Magic3
	dst[4] = h.features
	binary.BigEndian.PutUint64(dst[5:13], uint64(h.bucketWidth))
	binary.BigEndian.PutUint32(dst[13:17], uint32(h.count))
	binary.BigEndian.PutUint64(dst[17:25], uint64(h.base))
}

// defaultEncodeOptions builds the encoder configuration used when callers do
// not override a field.
func defaultEncodeOptions(opts ...EncodeOption) EncodeOptions {
	o := EncodeOptions{
		BucketWidth: DefaultBucketWidth,
		Limits:      Limits{},
	}
	for _, opt := range opts {
		opt(&o)
	}
	if o.BucketWidth == 0 {
		o.BucketWidth = DefaultBucketWidth
	}
	o.Limits = o.Limits.normalized()
	return o
}

// EncodeBlock compresses a non-empty timestamp sequence into a self-contained
// TSB1 block. The first value is stored verbatim; every later value is stored
// as an explicit-signed delta plus a signed bucket-index jump so the decoder
// can validate bucket boundaries independently of delta reconstruction.
func EncodeBlock(values []int64, opts ...EncodeOption) ([]byte, *BlockReport, error) {
	cfg := defaultEncodeOptions(opts...)
	if len(values) == 0 {
		return nil, nil, blockError(CodeEmptySequence, -1, 0,
			"timestamp sequence is empty")
	}
	if len(values) > cfg.Limits.MaxCount {
		return nil, nil, blockError(CodeCountLimit, 13, -1,
			"declared count exceeds MaxCount")
	}
	width := cfg.BucketWidth
	if width < MinBucketWidth || width > MaxBucketWidth {
		return nil, nil, blockError(CodeBadBucketWidth, 5, -1,
			"bucket width is outside [1, 1<<62]")
	}
	base := values[0]
	if base < 0 {
		return nil, nil, blockError(CodeTimestampOutOfRange, 17, 0,
			"base timestamp must be a non-negative Unix nanosecond")
	}

	features := FeatureExplicitSign | FeatureBucketCheck
	report := &BlockReport{
		Count:        len(values),
		BucketWidth:  width,
		Features:     features,
		Direction:    DirectionSigned,
		EncodedBytes: 0,
	}

	// Worst-case payload per record is two signed values at ten varint bytes
	// each plus their sign bytes. The hard block byte cap rejects runaway
	// input before the slice can grow beyond budget.
	capHint := HeaderSize + CRCmdSize + len(values)*22
	if capHint > cfg.Limits.MaxBlockBytes {
		capHint = cfg.Limits.MaxBlockBytes
	}
	out := make([]byte, 0, capHint)
	out = append(out, make([]byte, HeaderSize)...)

	prev := base
	prevBucket := bucketIndex(base, width)
	for i := 1; i < len(values); i++ {
		delta := values[i] - prev
		if delta < 0 {
			report.NegativeDeltas++
		}
		if mag := int64(absInt64(delta)); mag > report.MaxAbsDelta {
			report.MaxAbsDelta = mag
		}
		out = encodeSigned(out, delta)

		bucket := bucketIndex(values[i], width)
		jump := bucket - prevBucket
		if jump != 0 {
			report.CrossBucketTransitions++
		}
		out = encodeSigned(out, jump)
		prevBucket = bucket
		prev = values[i]

		if len(out)+CRCmdSize > cfg.Limits.MaxBlockBytes {
			return nil, nil, blockError(CodeBlockTooLarge, len(out), i,
				"encoded block exceeds MaxBlockBytes")
		}
	}

	putHeader(out[:HeaderSize], header{
		features:    features,
		bucketWidth: width,
		count:       uint32(len(values)),
		base:        base,
	})

	checksum := crc32.ChecksumIEEE(out)
	var trailer [CRCmdSize]byte
	binary.BigEndian.PutUint32(trailer[:], checksum)
	out = append(out, trailer[:]...)

	report.EncodedBytes = len(out)
	report.Checksum = checksum
	return out, report, nil
}

// MustEncodeBlock encodes values and panics on error; it is intended for
// trusted, compile-time-known fixtures and tests.
func MustEncodeBlock(values []int64, opts ...EncodeOption) []byte {
	block, _, err := EncodeBlock(values, opts...)
	if err != nil {
		panic(err)
	}
	return block
}
