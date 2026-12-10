// Package wal defines the on-disk write-ahead-log frame format and provides
// crash-safe streaming readers and writers.
//
// Frame layout (little endian):
//
//	magic(4) | flags(1) | type(1) | lsn(8) | datalen(4) | data | crc32c(4)
//
// The checksum covers every byte of the frame except the trailing crc field,
// including magic and length. A torn tail or a bit flip therefore always
// fails validation rather than being silently accepted.
package wal

import (
	"bufio"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
)

const (
	// Magic is written at the start of every frame and used for resync after
	// a torn write.
	Magic uint32 = 0x57_41_4C_46 // "WALF"

	headerSize = 4 + 1 + 1 + 8 + 4
	crcSize    = 4
	maxDataLen = 1 << 20
	// FrameMaxSize bounds a single frame: header + data + crc.
	FrameMaxSize = headerSize + maxDataLen + crcSize

	// TypeRecord carries a user log record.
	TypeRecord byte = 1
	// TypeCheckpoint carries a snapshot boundary marker.
	TypeCheckpoint byte = 2

	// FlagCommitted marks frames whose fsync completed before a crash.
	FlagCommitted byte = 1 << 0
)

var (
	// ErrChecksum is returned when a frame fails its CRC validation.
	ErrChecksum = errors.New("wal: frame checksum mismatch")
	// ErrTruncated is returned when a frame header or body is incomplete,
	// which is the expected signature of a torn tail after a hard crash.
	ErrTruncated = errors.New("wal: truncated frame")
)

var crcTable = crc32.MakeTable(crc32.Castagnoli)

// Frame is one decoded WAL frame.
type Frame struct {
	Type  byte
	Flags byte
	LSN   uint64
	Data  []byte
}

// Committed reports whether the frame was flagged as fsynced.
func (f Frame) Committed() bool { return f.Flags&FlagCommitted != 0 }

func appendFrame(dst []byte, f Frame) []byte {
	start := len(dst)
	dst = binary.LittleEndian.AppendUint32(dst, Magic)
	dst = append(dst, f.Flags, f.Type)
	dst = binary.LittleEndian.AppendUint64(dst, f.LSN)
	dst = binary.LittleEndian.AppendUint32(dst, uint32(len(f.Data)))
	dst = append(dst, f.Data...)
	sum := crc32.Checksum(dst[start:], crcTable)
	return binary.LittleEndian.AppendUint32(dst, sum)
}

// FrameSize returns the on-disk size of a frame carrying dataLen bytes.
func FrameSize(dataLen int) int { return headerSize + dataLen + crcSize }

// Reader streams frames and skips torn regions by resyncing on the magic word.
// It never seeks, so recovery can run on its own file descriptor independent
// of foreground I/O.
type Reader struct {
	r     *bufio.Reader
	hdr   [headerSize]byte
	valid uint64 // fully validated frames
	torn  uint64 // bytes discarded while resyncing
	bad   uint64 // frames rejected for checksum/magic corruption
	push  []byte // bytes retained after a successful resync
}

// NewReader wraps r as a frame reader.
func NewReader(r io.Reader) *Reader {
	return &Reader{r: bufio.NewReaderSize(r, 64*1024)}
}

// ValidFrames returns the number of frames that passed full validation.
func (r *Reader) ValidFrames() uint64 { return r.valid }

// TornBytes returns the number of bytes skipped during resync.
func (r *Reader) TornBytes() uint64 { return r.torn }

// RejectedFrames returns the number of corrupt frames skipped via resync.
func (r *Reader) RejectedFrames() uint64 { return r.bad }

// readExact fills p, preferring retained pushback bytes. It returns false at
// end of stream (a torn read) rather than a partial buffer.
func (r *Reader) readExact(p []byte) bool {
	if len(r.push) > 0 {
		n := copy(p, r.push)
		p = p[n:]
		r.push = r.push[n:]
	}
	if len(p) == 0 {
		return true
	}
	_, err := io.ReadFull(r.r, p)
	return err == nil
}

// Next returns the next validated frame. A clean end of stream or a torn tail
// returns ErrTruncated; torn bytes are accounted via TornBytes.
func (r *Reader) Next() (*Frame, error) {
	for {
		if !r.readExact(r.hdr[:]) {
			return nil, ErrTruncated
		}
		magic := binary.LittleEndian.Uint32(r.hdr[0:4])
		if magic != Magic {
			r.bad++
			if err := r.discardAndScan(headerSize); err != nil {
				return nil, err
			}
			continue
		}
		dataLen := binary.LittleEndian.Uint32(r.hdr[14:18])
		if dataLen > maxDataLen {
			r.bad++
			if err := r.discardAndScan(headerSize); err != nil {
				return nil, err
			}
			continue
		}
		body := make([]byte, dataLen+crcSize)
		if !r.readExact(body) {
			// Header intact but the body/crc never fully landed: a torn tail
			// at a hard crash, which is the end of the recoverable region.
			r.torn += uint64(headerSize + len(body))
			return nil, ErrTruncated
		}
		stored := binary.LittleEndian.Uint32(body[dataLen:])
		sum := crc32.Update(crc32.Checksum(r.hdr[:], crcTable), crcTable, body[:dataLen])
		if stored != sum {
			r.bad++
			if err := r.discardAndScan(headerSize + int(dataLen) + crcSize); err != nil {
				return nil, err
			}
			continue
		}
		r.valid++
		return &Frame{
			Flags: r.hdr[4],
			Type:  r.hdr[5],
			LSN:   binary.LittleEndian.Uint64(r.hdr[6:14]),
			Data:  append([]byte(nil), body[:dataLen]...),
		}, nil
	}
}

// discardAndScan drops already-consumed frame bytes (counted as torn) and
// then scans byte-wise for the next magic word. The matched magic is stashed
// in push so the following Next() begins exactly on the frame boundary.
func (r *Reader) discardAndScan(alreadyConsumed int) error {
	r.torn += uint64(alreadyConsumed)
	var want [4]byte
	binary.LittleEndian.PutUint32(want[:], Magic)
	matched := 0
	one := make([]byte, 1)
	for {
		if !r.readExact(one) {
			return io.EOF
		}
		r.torn++
		if one[0] != want[matched] {
			r.torn += uint64(matched)
			matched = 0
			continue
		}
		matched++
		if matched == 4 {
			r.torn -= 4 // magic bytes belong to the next frame
			r.push = append(r.push, want[:]...)
			return nil
		}
	}
}
