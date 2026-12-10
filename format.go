package tsbucket

import "fmt"

// On-disk magic prefix for every TSB1 block.
const (
	Magic0 uint8 = 'T'
	Magic1 uint8 = 'S'
	Magic2 uint8 = 'B'
	Magic3 uint8 = '1'
)

// Feature flags stored in the fixed header.
const (
	FeatureExplicitSign uint8 = 1 << 0
	FeatureBucketCheck  uint8 = 1 << 1
	FeatureReserved           = 0xFC
)

// Sign tag values used by the explicit-sign signed encoding.
const (
	SignPositive uint8 = 0
	SignNegative uint8 = 1
)

// DirectionPolicy selects whether negative deltas are accepted while
// decoding. Encoding always records the true sign of each delta.
type DirectionPolicy uint8

const (
	DirectionNonDecreasing DirectionPolicy = 0
	DirectionSigned        DirectionPolicy = 1
)

// Structural limits. Defaults mirror the reference implementation and the
// hard bounds are enforced before any allocation proportional to an input.
const (
	HeaderSize           = 25
	CRCmdSize            = 4
	MinBlockSize         = HeaderSize + CRCmdSize
	DefaultMaxCount      = 1_000_000
	DefaultMaxBlockBytes = 64 * 1024 * 1024
	HardMaxCount         = 8_000_000
	HardMemoryBytes      = 128 * 1024 * 1024
	DefaultBucketWidth   = int64(60_000_000_000)
	MinBucketWidth       = int64(1)
	MaxBucketWidth       = int64(1) << 62
)

// header is the fixed-width, big-endian block prefix.
type header struct {
	features    uint8
	bucketWidth int64
	count       uint32
	base        int64
}

// Limits bounds resource use while encoding or decoding.
type Limits struct {
	MaxCount      int
	MaxBlockBytes int
	MemoryBytes   int
}

// normalized fills unset/non-sensical limits with defaults and clamps them to
// the hard caps. The receiver is small and returned by value.
func (l Limits) normalized() Limits {
	out := l
	if out.MaxCount <= 0 {
		out.MaxCount = DefaultMaxCount
	}
	if out.MaxCount > HardMaxCount {
		out.MaxCount = HardMaxCount
	}
	if out.MaxBlockBytes <= 0 {
		out.MaxBlockBytes = DefaultMaxBlockBytes
	}
	if out.MaxBlockBytes > DefaultMaxBlockBytes {
		out.MaxBlockBytes = DefaultMaxBlockBytes
	}
	if out.MemoryBytes <= 0 {
		out.MemoryBytes = HardMemoryBytes
	}
	if out.MemoryBytes > HardMemoryBytes {
		out.MemoryBytes = HardMemoryBytes
	}
	return out
}

// EncodeOptions configures EncodeBlock.
type EncodeOptions struct {
	BucketWidth int64
	Limits      Limits
}

// EncodeOption mutates EncodeOptions.
type EncodeOption func(*EncodeOptions)

// DecodeOptions configures DecodeBlock.
type DecodeOptions struct {
	Limits    Limits
	Direction DirectionPolicy
}

// DecodeOption mutates DecodeOptions.
type DecodeOption func(*DecodeOptions)

// WithBucketWidth sets the encoder bucket width in nanoseconds.
func WithBucketWidth(width int64) EncodeOption {
	return func(o *EncodeOptions) { o.BucketWidth = width }
}

// WithEncodeLimits overrides encoder resource limits.
func WithEncodeLimits(l Limits) EncodeOption {
	return func(o *EncodeOptions) { o.Limits = l }
}

// WithDecodeLimits overrides decoder resource limits.
func WithDecodeLimits(l Limits) DecodeOption {
	return func(o *DecodeOptions) { o.Limits = l }
}

// WithDirection selects the delta direction policy used while decoding.
func WithDirection(d DirectionPolicy) DecodeOption {
	return func(o *DecodeOptions) { o.Direction = d }
}

// RejectNegativeDeltas is the non-decoding profile: any negative delta fails.
func RejectNegativeDeltas() DecodeOption {
	return WithDirection(DirectionNonDecreasing)
}

// ErrorCode is the stable machine-readable failure category.
type ErrorCode string

const (
	CodeBadMagic            ErrorCode = "bad_magic"
	CodeBadFlags            ErrorCode = "bad_flags"
	CodeBadBucketWidth      ErrorCode = "bad_bucket_width"
	CodeEmptySequence       ErrorCode = "empty_sequence"
	CodeCountLimit          ErrorCode = "count_limit"
	CodeBlockTooLarge       ErrorCode = "block_too_large"
	CodeTruncatedHeader     ErrorCode = "truncated_header"
	CodeTruncatedTail       ErrorCode = "truncated_tail"
	CodeTruncatedChecksum   ErrorCode = "truncated_checksum"
	CodeTrailingBytes       ErrorCode = "trailing_bytes"
	CodeBadSign             ErrorCode = "bad_sign"
	CodeNonCanonicalVarint  ErrorCode = "noncanonical_varint"
	CodeVarintOverflow      ErrorCode = "varint_overflow"
	CodeDeltaOverflow       ErrorCode = "delta_overflow"
	CodeTimestampOutOfRange ErrorCode = "timestamp_out_of_range"
	CodeBucketJumpMismatch  ErrorCode = "bucket_jump_mismatch"
	CodeNegativeDelta       ErrorCode = "negative_delta"
	CodeChecksumMismatch    ErrorCode = "checksum_mismatch"
)

// ErrInvalidBlock is the sentinel wrapped by every decode/validate failure.
var ErrInvalidBlock = fmt.Errorf("invalid tsbucket block")

// Error carries a stable code plus the byte offset and value index where the
// failure was detected.
type Error struct {
	Code   ErrorCode
	Offset int
	Index  int
	Detail string
}

func (e *Error) Error() string {
	return fmt.Sprintf("tsbucket: %s at offset %d index %d: %s",
		e.Code, e.Offset, e.Index, e.Detail)
}

func (e *Error) Unwrap() error { return ErrInvalidBlock }

func blockError(code ErrorCode, offset, index int, detail string, args ...any) *Error {
	if len(args) > 0 {
		detail = fmt.Sprintf(detail, args...)
	}
	return &Error{Code: code, Offset: offset, Index: index, Detail: detail}
}

// BlockReport summarizes a successfully encoded or decoded block.
type BlockReport struct {
	Count                  int
	BucketWidth            int64
	Features               uint8
	Direction              DirectionPolicy
	NegativeDeltas         int
	CrossBucketTransitions int
	MaxAbsDelta            int64
	EncodedBytes           int
	Checksum               uint32
}
