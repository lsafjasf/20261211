package logdir

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"time"
)

func (l *Log) recover(m *manifest) error {
	start := time.Now()
	listed := make(map[uint64]segmentMeta, len(m.Segments))
	var active segmentMeta
	var maxID uint64
	for _, seg := range m.Segments {
		listed[seg.ID] = seg
		if seg.ID > maxID {
			maxID = seg.ID
		}
		if seg.ID == m.Active {
			active = seg
		}
	}
	activePath := filepath.Join(l.cfg.Dir, segmentName(active.ID))
	f, err := os.OpenFile(activePath, os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("logdir: open active segment: %w", err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	if info.Size() < l.cfg.SegmentSize {
		if err := reserveFile(f, l.cfg.SegmentSize); err != nil {
			_ = f.Close()
			return fmt.Errorf("logdir: reserve active segment: %w", err)
		}
	}
	scanLimit := info.Size()
	if scanLimit < l.cfg.SegmentSize {
		scanLimit = l.cfg.SegmentSize
	}
	recovered, err := scanCommitted(f, scanLimit)
	if err != nil {
		_ = f.Close()
		return err
	}
	if recovered < active.Bytes {
		_ = f.Close()
		return fmt.Errorf("%w: segment %d has %d bytes, manifest has %d",
			ErrSegmentTruncated, active.ID, recovered, active.Bytes)
	}

	refs := make([]segmentRef, 0, len(m.Segments))
	for _, meta := range m.Segments {
		path := filepath.Join(l.cfg.Dir, segmentName(meta.ID))
		if meta.ID == active.ID {
			refs = append(refs, segmentRef{id: meta.ID, bytes: recovered})
			continue
		}
		st, statErr := os.Stat(path)
		if statErr != nil {
			_ = f.Close()
			return fmt.Errorf("logdir: sealed segment %d: %w", meta.ID, statErr)
		}
		if st.Size() < meta.Bytes {
			_ = f.Close()
			return fmt.Errorf("%w: sealed segment %d", ErrSegmentTruncated, meta.ID)
		}
		if st.Size() > meta.Bytes {
			_ = os.Truncate(path, meta.Bytes)
		}
		refs = append(refs, segmentRef{id: meta.ID, bytes: meta.Bytes, sealed: true})
	}
	if err := l.removeUnlisted(listed); err != nil {
		_ = f.Close()
		return err
	}

	l.current = &segmentFile{id: active.ID, path: activePath, file: f}
	l.currentID = active.ID
	l.currentBytes = recovered
	l.segments = refs
	l.nextID = maxID + 1
	if err := l.persistManifestLocked(); err != nil {
		_ = f.Close()
		return err
	}
	l.stats.RecoveryNanos = time.Since(start).Nanoseconds()
	return nil
}

func (l *Log) removeUnlisted(listed map[uint64]segmentMeta) error {
	ids, err := listSegmentIDs(l.cfg.Dir)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if _, ok := listed[id]; ok {
			continue
		}
		if err := os.Remove(filepath.Join(l.cfg.Dir, segmentName(id))); err != nil &&
			!errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func scanCommitted(f *os.File, limit int64) (int64, error) {
	var hdr [frameHeader]byte
	var zero [frameHeader]byte
	r := bufio.NewReaderSize(io.NewSectionReader(f, 0, limit), 64<<10)
	offset := int64(0)
	for offset+frameHeader <= limit {
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return offset, nil
			}
			return offset, err
		}
		if bytes.Equal(hdr[:], zero[:]) {
			return offset, nil
		}
		payloadLen, wantCRC, ok := decodeFrameHeader(hdr[:])
		if !ok {
			return offset, nil
		}
		if payloadLen < 0 || offset+frameHeader+int64(payloadLen) > limit {
			return offset, nil
		}
		payload := make([]byte, payloadLen)
		if payloadLen > 0 {
			if _, err := io.ReadFull(r, payload); err != nil {
				return offset, nil
			}
		}
		if crc32.Checksum(payload, crcTable) != wantCRC {
			return offset, nil
		}
		offset += frameHeader + int64(payloadLen)
	}
	return offset, nil
}
