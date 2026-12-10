package wal

import "errors"

var (
	ErrClosed          = errors.New("wal: writer is closed")
	ErrInvalidWriter   = errors.New("wal: writer id is empty or too long")
	ErrPayloadTooLarge = errors.New("wal: payload exceeds configured maximum")
	ErrTornTail        = errors.New("wal: truncated frame at end of segment")
	ErrChecksum        = errors.New("wal: frame checksum mismatch")
)
