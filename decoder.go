package tsbucket

import (
	"encoding/binary"
	"hash/crc32"
)

// readHeader parses and validates the fixed 25-byte header. It returns the
// parsed header and the byte index immediately following it.
func readHeader(data []byte) (header, int, error) {
	if len(data) < HeaderSize {
		return header{}, len(data), blockError(CodeTruncatedHeader, len(data), -1,
			"fixed header is incomplete")
	}
	if data[0] != Magic0 || data[1] != Magic1 || data[2] != Magic2 || data[3] != Magic3 {
		return header{}, 0, blockError(CodeBadMagic, 0, -1,
			"expected TSB1 magic")
	}
	features := data[4]
	if features&FeatureReserved != 0 {
		return header{}, 4, blockError(CodeBadFlags, 4, -1,
			"reserved feature bits are set")
	}
	if features&(FeatureExplicitSign|FeatureBucketCheck) !=
		(FeatureExplicitSign | FeatureBucketCheck) {
		return header{}, 4, blockError(CodeBadFlags, 4, -1,
			"sign and bucket validation modes are required")
	}
	width := int64(binary.BigEndian.Uint64(data[5:13]))
	if width < MinBucketWidth || width > MaxBucketWidth {
		return header{}, 5, blockError(CodeBadBucketWidth, 5, -1,
			"bucket width is outside [1, 1<<62]")
	}
	count := int(binary.BigEndian.Uint32(data[13:17]))
	base := int64(binary.BigEndian.Uint64(data[17:25]))
	return header{
		features:    features,
		bucketWidth: width,
		count:       uint32(count),
		base:        base,
	}, HeaderSize, nil
}

func defaultDecodeOptions(opts ...DecodeOption) DecodeOptions {
	o := DecodeOptions{
		Limits:    Limits{},
		Direction: DirectionSigned,
	}
	for _, opt := range opts {
		opt(&o)
	}
	o.Limits = o.Limits.normalized()
	if o.Direction != DirectionNonDecreasing && o.Direction != DirectionSigned {
		o.Direction = DirectionSigned
	}
	return o
}

// DecodeBlock validates a TSB1 block and reconstructs every timestamp. Any
// structural, sign, bucket-boundary, truncation or checksum failure is returned
// as an *Error wrapping ErrInvalidBlock and no partial value slice escapes.
func DecodeBlock(data []byte, opts ...DecodeOption) ([]int64, *BlockReport, error) {
	cfg := defaultDecodeOptions(opts...)

	h, _, err := readHeader(data)
	if err != nil {
		return nil, nil, err
	}
	if h.count == 0 {
		return nil, nil, blockError(CodeEmptySequence, 13, -1,
			"block must contain at least one timestamp")
	}
	if int(h.count) > cfg.Limits.MaxCount {
		return nil, nil, blockError(CodeCountLimit, 13, -1,
			"declared count exceeds MaxCount")
	}
	if len(data) > cfg.Limits.MaxBlockBytes {
		return nil, nil, blockError(CodeBlockTooLarge, len(data), -1,
			"block exceeds MaxBlockBytes")
	}
	if h.base < 0 {
		return nil, nil, blockError(CodeTimestampOutOfRange, 17, 0,
			"base timestamp must be a non-negative Unix nanosecond")
	}

	// The CRC trailer must be fully present before any record is consumed.
	if len(data) < HeaderSize+CRCmdSize {
		return nil, nil, blockError(CodeTruncatedChecksum, len(data), -1,
			"CRC trailer is incomplete")
	}

	values := make([]int64, 0, h.count)
	values = append(values, h.base)
	report := &BlockReport{
		Count:        int(h.count),
		BucketWidth:  h.bucketWidth,
		Features:     h.features,
		Direction:    cfg.Direction,
		EncodedBytes: len(data),
	}

	r := byteReader{data: data[HeaderSize : len(data)-CRCmdSize]}
	r.baseOffset = HeaderSize
	prev := h.base
	prevBucket := bucketIndex(h.base, h.bucketWidth)

	for index := 1; index < int(h.count); index++ {
		r.record = index
		deltaSignAt := HeaderSize + r.off
		delta, err := r.readSigned(index)
		if err != nil {
			return nil, nil, err
		}
		if delta < 0 {
			report.NegativeDeltas++
			if cfg.Direction == DirectionNonDecreasing {
				return nil, nil, blockError(CodeNegativeDelta,
					deltaSignAt+1, index,
					"monotonic profile rejects a negative delta")
			}
		}
		next, ok := addInt64(prev, delta)
		if !ok {
			return nil, nil, blockError(CodeDeltaOverflow, HeaderSize+r.off, index,
				"delta reconstruction leaves int64 timestamp domain")
		}
		if mag := int64(absInt64(delta)); mag > report.MaxAbsDelta {
			report.MaxAbsDelta = mag
		}

		jumpSignAt := HeaderSize + r.off
		jump, err := r.readSigned(index)
		if err != nil {
			return nil, nil, err
		}
		bucket := bucketIndex(next, h.bucketWidth)
		if jump != bucket-prevBucket {
			return nil, nil, blockError(CodeBucketJumpMismatch, jumpSignAt+1, index,
				"claimed bucket jump %d does not match boundary jump %d",
				jump, bucket-prevBucket)
		}
		if jump != 0 {
			report.CrossBucketTransitions++
		}
		prevBucket = bucket
		prev = next
		values = append(values, next)
	}

	if r.off != len(r.data) {
		return nil, nil, blockError(CodeTrailingBytes, HeaderSize+r.off, int(h.count),
			"record bytes remain after declared count")
	}

	stored := binary.BigEndian.Uint32(data[len(data)-CRCmdSize:])
	actual := crc32.ChecksumIEEE(data[:len(data)-CRCmdSize])
	if stored != actual {
		return nil, nil, blockError(CodeChecksumMismatch, len(data)-CRCmdSize, -1,
			"CRC32 does not match block content")
	}
	report.Checksum = actual
	return values, report, nil
}
