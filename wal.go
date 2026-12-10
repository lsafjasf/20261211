package walcap

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const segmentPrefix = "wal-"
const segmentSuffix = ".seg"

type segment struct {
	id      uint64
	path    string
	file    *os.File
	offset  int64
	records int
}

type writeReq struct {
	seq       uint64
	frame     []byte
	startedAt time.Time
	done      chan error
}

// WAL is an append-only segmented write-ahead log. A successful Append
// returns only after its complete frame and the segment metadata needed to
// find it have been fsynced.
type WAL struct {
	opts Options

	mu          sync.Mutex
	cond        *sync.Cond
	reqs        []*writeReq
	closing     bool
	crashed     bool
	closed      bool
	fatal       error
	active      *segment // owned by the writer goroutine
	segments    []*segment
	nextSegID   uint64
	nextSeq     uint64
	durableSeq  uint64
	capacity    int64
	admitted    int64
	committed   int64
	pending     int64
	physical    int64
	spaceNotify chan struct{}
	writerDone  chan struct{}

	expandMu              sync.Mutex
	autoExpanding         bool
	manifestGen           uint64
	expansions            uint64
	lastExpansionDuration time.Duration
	maxExpansionDuration  time.Duration
	expansionTempBytes    int64
	maxQueueWait          time.Duration
	maxAppendLatency      time.Duration
}

type recoveredSegment struct {
	id          uint64
	sealed      bool
	records     int
	validEnd    int64
	physicalLen int64
}

type recovery struct {
	nextSeq    uint64
	validBytes int64
	maxSegID   uint64
	segments   []recoveredSegment
}

// Open recovers the WAL, reuses a clean unsealed tail, and starts one group
// commit writer. Recovery never copies committed segments; it only truncates
// a torn, unacknowledged suffix.
func Open(opts Options) (*WAL, error) {
	normalized, err := opts.normalized()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(normalized.Dir, 0o755); err != nil {
		return nil, fmt.Errorf("walcap: create dir: %w", err)
	}
	slot, err := loadOrCreateManifest(normalized.Dir, normalized.InitialCapacityBytes)
	if err != nil {
		return nil, fmt.Errorf("walcap: load capacity: %w", err)
	}
	rec, err := recoverSegments(normalized)
	if err != nil {
		return nil, err
	}

	capacity := slot.capacity
	if capacity < rec.validBytes {
		capacity = rec.validBytes
		slot, err = persistManifest(normalized.Dir, slot, capacity)
		if err != nil {
			return nil, fmt.Errorf("walcap: repair capacity: %w", err)
		}
	}

	w := &WAL{
		opts:        normalized,
		nextSegID:   rec.maxSegID + 1,
		nextSeq:     rec.nextSeq,
		durableSeq:  rec.nextSeq - 1,
		capacity:    capacity,
		admitted:    rec.validBytes,
		committed:   rec.validBytes,
		manifestGen: slot.generation,
		spaceNotify: make(chan struct{}),
		writerDone:  make(chan struct{}),
	}
	w.cond = sync.NewCond(&w.mu)
	for _, recovered := range rec.segments {
		w.segments = append(w.segments, &segment{id: recovered.id, path: segmentPath(w.opts.Dir, recovered.id)})
	}

	if len(rec.segments) > 0 {
		last := rec.segments[len(rec.segments)-1]
		if !last.sealed {
			active, err := reuseSegment(normalized.Dir, last)
			if err != nil {
				return nil, err
			}
			w.active = active
		}
	}
	if w.active == nil {
		active, err := createSegment(normalized.Dir, w.nextSegID)
		if err != nil {
			return nil, err
		}
		w.nextSegID++
		w.active = active
		w.segments = append(w.segments, active)
	}
	w.physical = segmentBytesOnDisk(normalized.Dir) + manifestSizeOnDisk(normalized.Dir)
	go w.runWriter()
	return w, nil
}

func recoverSegments(opts Options) (recovery, error) {
	ids, err := listSegmentIDs(opts.Dir)
	if err != nil {
		return recovery{}, err
	}
	rec := recovery{nextSeq: 1}
	removed := false
	for len(ids) > 0 {
		last := ids[len(ids)-1]
		info, err := os.Stat(segmentPath(opts.Dir, last))
		if err != nil {
			return recovery{}, err
		}
		if info.Size() >= segmentHeaderSize {
			break
		}
		// The header is synced before the segment receives any record,
		// so a short final header cannot hide an acknowledged write.
		if err := os.Remove(segmentPath(opts.Dir, last)); err != nil {
			return recovery{}, err
		}
		removed = true
		if last > rec.maxSegID {
			rec.maxSegID = last
		}
		ids = ids[:len(ids)-1]
	}
	if removed {
		if err := syncDir(opts.Dir); err != nil {
			return recovery{}, err
		}
	}
	var expectedSeq uint64 = 1
	for index, id := range ids {
		allowTorn := index == len(ids)-1
		scan, err := scanSegment(segmentPath(opts.Dir, id), id, opts.MaxRecordBytes,
			allowTorn, func(seq uint64, payload []byte) error {
				if seq != expectedSeq {
					return fmt.Errorf("%w: sequence %d, want %d",
						ErrCorrupt, seq, expectedSeq)
				}
				expectedSeq++
				rec.validBytes += int64(recordHeaderSize + len(payload))
				return nil
			})
		if err != nil {
			return recovery{}, err
		}
		if id > rec.maxSegID {
			rec.maxSegID = id
		}
		rec.segments = append(rec.segments, recoveredSegment{
			id:          id,
			sealed:      scan.sealed,
			records:     scan.records,
			validEnd:    scan.validEnd,
			physicalLen: scan.physicalLen,
		})
		if !scan.sealed && index != len(ids)-1 {
			return recovery{}, fmt.Errorf("%w: unsealed non-final segment %d", ErrCorrupt, id)
		}
	}
	rec.nextSeq = expectedSeq
	return rec, nil
}

func reuseSegment(dir string, recovered recoveredSegment) (*segment, error) {
	path := segmentPath(dir, recovered.id)
	file, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if recovered.physicalLen != recovered.validEnd {
		if err := file.Truncate(recovered.validEnd); err != nil {
			file.Close()
			return nil, fmt.Errorf("walcap: truncate torn tail: %w", err)
		}
		if err := file.Sync(); err != nil {
			file.Close()
			return nil, fmt.Errorf("walcap: sync truncated tail: %w", err)
		}
	}
	return &segment{
		id:      recovered.id,
		path:    path,
		file:    file,
		offset:  recovered.validEnd,
		records: recovered.records,
	}, nil
}

func createSegment(dir string, id uint64) (*segment, error) {
	path := segmentPath(dir, id)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	header := encodeSegmentHeader(id)
	if _, err := file.WriteAt(header, 0); err != nil {
		file.Close()
		return nil, err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return nil, err
	}
	if err := syncDir(dir); err != nil {
		file.Close()
		return nil, err
	}
	return &segment{
		id:     id,
		path:   path,
		file:   file,
		offset: segmentHeaderSize,
	}, nil
}

func segmentPath(dir string, id uint64) string {
	return filepath.Join(dir, fmt.Sprintf("%s%020d%s", segmentPrefix, id, segmentSuffix))
}

func segmentBytesOnDisk(dir string) int64 {
	ids, err := listSegmentIDs(dir)
	if err != nil {
		return 0
	}
	var total int64
	for _, id := range ids {
		if info, err := os.Stat(segmentPath(dir, id)); err == nil {
			total += info.Size()
		}
	}
	return total
}

func listSegmentIDs(dir string) ([]uint64, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var ids []uint64
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), segmentPrefix) ||
			!strings.HasSuffix(entry.Name(), segmentSuffix) {
			continue
		}
		raw := strings.TrimSuffix(strings.TrimPrefix(entry.Name(), segmentPrefix), segmentSuffix)
		id, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			continue
		}
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids, nil
}
