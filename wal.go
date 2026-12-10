package memtable

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
)

const (
	walMagic       uint64 = 0x314c4157544d4d31 // "1MMTWAL1" in little endian
	walTrailer     uint64 = 0x31444e454c415731 // "1WALEND1" in little endian
	walHeaderSize         = 16
	walTrailerSize        = 8
	walSuffix             = ".wal"
)

type walSegment struct {
	id      uint64
	path    string
	file    *os.File
	size    int64
	lastSeq uint64
}

type walBatch struct {
	segment *walSegment
	data    []byte
	lastSeq uint64
	final   bool
}

type wal struct {
	mu            sync.Mutex
	dir           string
	segmentBytes  int64
	active        *walSegment
	pending       []byte
	pendingLast   uint64
	nextID        uint64
	closed        []*walSegment
	err           error
	dirSyncNeeded bool
}

func openWAL(dir string, segmentBytes int64) (*wal, error) {
	w := &wal{dir: dir, segmentBytes: segmentBytes}
	segs, err := listWALSegments(dir)
	if err != nil {
		return nil, err
	}
	for _, id := range segs {
		if id >= w.nextID {
			w.nextID = id + 1
		}
	}
	seg, err := w.createSegment()
	if err != nil {
		return nil, err
	}
	w.active = seg
	return w, nil
}

func (w *wal) createSegment() (*walSegment, error) {
	id := w.nextID
	w.nextID++
	path := filepath.Join(w.dir, fmt.Sprintf("wal-%020d%s", id, walSuffix))
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	var header [walHeaderSize]byte
	binary.LittleEndian.PutUint64(header[0:8], walMagic)
	binary.LittleEndian.PutUint64(header[8:16], id)
	if _, err := f.Write(header[:]); err != nil {
		_ = f.Close()
		return nil, err
	}
	w.dirSyncNeeded = true
	return &walSegment{id: id, path: path, file: f, size: walHeaderSize}, nil
}

func (w *wal) append(record []byte, seq uint64) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return w.err
	}
	w.pending = append(w.pending, record...)
	w.pendingLast = seq
	return nil
}

// nextBatch transfers all currently buffered records to the sync worker. The
// active WAL file is rotated only when its queued size reaches the threshold,
// so memtable rotation never waits for file creation or fsync.
func (w *wal) nextBatch() (walBatch, bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return walBatch{}, false, w.err
	}
	if len(w.pending) == 0 {
		return walBatch{}, false, nil
	}
	seg := w.active
	data := w.pending
	lastSeq := w.pendingLast
	w.pending = make([]byte, 0, cap(data)/2)
	w.pendingLast = 0
	final := seg.size+int64(len(data)) >= w.segmentBytes
	if final {
		next, err := w.createSegment()
		if err != nil {
			w.err = err
			return walBatch{}, false, err
		}
		w.active = next
	}
	seg.size += int64(len(data))
	return walBatch{segment: seg, data: data, lastSeq: lastSeq, final: final}, true, nil
}

func (w *wal) writeAndSync(batch walBatch) error {
	if _, err := batch.segment.file.Write(batch.data); err != nil {
		return err
	}
	if batch.final {
		var trailer [walTrailerSize]byte
		binary.LittleEndian.PutUint64(trailer[:], walTrailer)
		if _, err := batch.segment.file.Write(trailer[:]); err != nil {
			return err
		}
	}
	if err := batch.segment.file.Sync(); err != nil {
		return err
	}
	w.mu.Lock()
	batch.segment.lastSeq = batch.lastSeq
	if batch.final {
		_ = batch.segment.file.Close()
		batch.segment.file = nil
		w.closed = append(w.closed, batch.segment)
	}
	needDirSync := w.dirSyncNeeded
	w.dirSyncNeeded = false
	w.mu.Unlock()
	if needDirSync {
		return syncDir(w.dir)
	}
	return nil
}

func (w *wal) fail(err error) {
	w.mu.Lock()
	if w.err == nil {
		w.err = err
	}
	w.mu.Unlock()
}

// trim deletes closed segments whose complete sequence range is already
// represented by durable SSTables.
func (w *wal) trim(flushedSeq uint64) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	kept := w.closed[:0]
	removed := false
	for _, seg := range w.closed {
		if seg.lastSeq != 0 && seg.lastSeq <= flushedSeq {
			if err := os.Remove(seg.path); err != nil && !os.IsNotExist(err) {
				return err
			}
			removed = true
			continue
		}
		kept = append(kept, seg)
	}
	w.closed = kept
	if removed {
		return syncDir(w.dir)
	}
	return nil
}

func (w *wal) close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	var first error
	if w.active != nil {
		if err := w.active.file.Close(); err != nil {
			first = err
		}
	}
	for _, seg := range w.closed {
		if seg.file == nil {
			continue
		}
		if err := seg.file.Close(); err != nil && first == nil {
			first = err
		}
	}
	return first
}

func listWALSegments(dir string) ([]uint64, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var ids []uint64
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasPrefix(ent.Name(), "wal-") ||
			!strings.HasSuffix(ent.Name(), walSuffix) {
			continue
		}
		raw := strings.TrimSuffix(strings.TrimPrefix(ent.Name(), "wal-"), walSuffix)
		id, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			continue
		}
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids, nil
}

type recoveredRecord struct {
	typ   byte
	seq   uint64
	key   []byte
	value []byte
}

func replayWAL(dir string, fn func(recoveredRecord) error) (uint64, error) {
	ids, err := listWALSegments(dir)
	if err != nil {
		return 0, err
	}
	var maxSeq uint64
	for _, id := range ids {
		path := filepath.Join(dir, fmt.Sprintf("wal-%020d%s", id, walSuffix))
		seq, err := replayWALFile(path, fn)
		if err != nil {
			return maxSeq, err
		}
		if seq > maxSeq {
			maxSeq = seq
		}
	}
	return maxSeq, nil
}

func replayWALFile(path string, fn func(recoveredRecord) error) (uint64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	var header [walHeaderSize]byte
	if _, err := io.ReadFull(f, header[:]); err != nil {
		return 0, nil
	}
	if binary.LittleEndian.Uint64(header[0:8]) != walMagic {
		return 0, fmt.Errorf("%w: %s: bad header", ErrCorruptWAL, path)
	}
	parseLimit := info.Size()
	finalized := false
	if info.Size() >= walHeaderSize+walTrailerSize {
		var trailer [walTrailerSize]byte
		if _, err := f.ReadAt(trailer[:], info.Size()-walTrailerSize); err != nil {
			return 0, err
		}
		if binary.LittleEndian.Uint64(trailer[:]) == walTrailer {
			finalized = true
			parseLimit -= walTrailerSize
		}
	}
	var maxSeq uint64
	var recHeader [recordHeaderBytes]byte
	offset := int64(walHeaderSize)
	for {
		if offset >= parseLimit {
			if finalized || offset == info.Size() {
				return maxSeq, nil
			}
		}
		n, err := io.ReadFull(f, recHeader[:])
		offset += int64(n)
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			if finalized {
				return maxSeq, fmt.Errorf("%w: %s: truncated finalized record header", ErrCorruptWAL, path)
			}
			return maxSeq, nil
		}
		if err != nil {
			return maxSeq, err
		}
		payloadLen := int(binary.LittleEndian.Uint32(recHeader[0:4]))
		if payloadLen < recordFixedBytes || payloadLen > 1<<30 {
			if !finalized && offset >= parseLimit {
				return maxSeq, nil
			}
			return maxSeq, fmt.Errorf("%w: %s: invalid record length", ErrCorruptWAL, path)
		}
		payload := make([]byte, payloadLen)
		n, err = io.ReadFull(f, payload)
		offset += int64(n)
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			if finalized {
				return maxSeq, fmt.Errorf("%w: %s: truncated finalized record body", ErrCorruptWAL, path)
			}
			return maxSeq, nil
		}
		if err != nil {
			return maxSeq, err
		}
		if recordChecksum(payload) != binary.LittleEndian.Uint32(recHeader[4:8]) {
			if !finalized && offset >= parseLimit {
				return maxSeq, nil
			}
			return maxSeq, fmt.Errorf("%w: %s: checksum mismatch", ErrCorruptWAL, path)
		}
		rec, ok := decodeRecordPayload(payload)
		if !ok {
			return maxSeq, fmt.Errorf("%w: %s: malformed payload", ErrCorruptWAL, path)
		}
		if rec.seq > maxSeq {
			maxSeq = rec.seq
		}
		if err := fn(recoveredRecord{typ: rec.typ, seq: rec.seq, key: rec.key, value: rec.value}); err != nil {
			return maxSeq, err
		}
		if offset > parseLimit {
			return maxSeq, fmt.Errorf("%w: %s: record crosses segment limit", ErrCorruptWAL, path)
		}
	}
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
