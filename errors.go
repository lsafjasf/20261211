package memtable

import "errors"

var (
	ErrClosed       = errors.New("memtable: engine is closed")
	ErrCorruptWAL   = errors.New("memtable: corrupt write-ahead log")
	ErrCorruptSST   = errors.New("memtable: corrupt sorted table")
	ErrCommitFailed = errors.New("memtable: durable commit failed")
)
