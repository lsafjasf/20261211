package logdir

import (
	"bufio"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
)

// RecordFunc receives each committed record in segment order.
type RecordFunc func(payload []byte, pos Position) error

// ReadAll streams committed records in order. Appends may proceed concurrently
// after the read snapshot is taken.
func (l *Log) ReadAll(fn RecordFunc) (int, error) {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return 0, ErrClosed
	}
	if l.broken == nil {
		if err := l.syncCurrentLocked(); err != nil {
			l.mu.Unlock()
			return 0, err
		}
	}
	refs := append([]segmentRef(nil), l.segments...)
	files := make([]*os.File, len(refs))
	for i, ref := range refs {
		f, err := os.Open(filepath.Join(l.cfg.Dir, segmentName(ref.id)))
		if err != nil {
			for j := 0; j < i; j++ {
				_ = files[j].Close()
			}
			l.mu.Unlock()
			return 0, err
		}
		files[i] = f
	}
	l.mu.Unlock()
	defer func() {
		for _, f := range files {
			if f != nil {
				_ = f.Close()
			}
		}
	}()

	count := 0
	for i, ref := range refs {
		err := readSegment(files[i], ref.id, ref.bytes, func(payload []byte, offset int64) error {
			count++
			return fn(payload, Position{Segment: ref.id, Offset: offset, Length: int32(len(payload))})
		})
		if err != nil {
			return count, err
		}
	}
	return count, nil
}

func readSegment(f *os.File, id uint64, limit int64, fn func([]byte, int64) error) error {
	var hdr [frameHeader]byte
	r := bufio.NewReaderSize(io.NewSectionReader(f, 0, limit), 64<<10)
	offset := int64(0)
	for offset < limit {
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			return fmt.Errorf("logdir: read segment %d header at %d: %w", id, offset, err)
		}
		payloadLen, wantCRC, ok := decodeFrameHeader(hdr[:])
		if !ok {
			return fmt.Errorf("logdir: invalid record header in segment %d at %d", id, offset)
		}
		if offset+frameHeader+int64(payloadLen) > limit {
			return fmt.Errorf("logdir: record crosses committed end in segment %d at %d", id, offset)
		}
		payload := make([]byte, payloadLen)
		if payloadLen > 0 {
			if _, err := io.ReadFull(r, payload); err != nil {
				return err
			}
		}
		if crc32.Checksum(payload, crcTable) != wantCRC {
			return fmt.Errorf("%w: segment %d offset %d", errBadCRC, id, offset)
		}
		if err := fn(payload, offset); err != nil {
			return err
		}
		offset += frameHeader + int64(payloadLen)
	}
	if offset != limit {
		return errors.New("logdir: committed segment boundary is not frame-aligned")
	}
	return nil
}
