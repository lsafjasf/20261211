package walfence

import "errors"

var (
	ErrClosed           = errors.New("walfence: store is closed")
	ErrBadMagic         = errors.New("walfence: bad WAL frame magic")
	ErrHeaderCRC        = errors.New("walfence: frame header CRC mismatch")
	ErrRecordCRC        = errors.New("walfence: frame record CRC mismatch")
	ErrFrameTooLarge    = errors.New("walfence: frame exceeds size limit")
	ErrShortFrameBody   = errors.New("walfence: short frame body")
	ErrCorruptWAL       = errors.New("walfence: corrupt WAL")
	ErrInvalidToken     = errors.New("walfence: invalid writer generation token")
	ErrStaleGeneration  = errors.New("walfence: stale generation commit rejected")
	ErrFenceInProgress  = errors.New("walfence: generation fence is in progress")
	ErrInvalidRequest   = errors.New("walfence: invalid write request")
	ErrFenceUnavailable = errors.New("walfence: fence cannot start while closed")
)

func isRetryableRejection(err error) bool {
	return errors.Is(err, ErrFenceInProgress) || errors.Is(err, ErrStaleGeneration)
}
