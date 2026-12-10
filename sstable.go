package memtable

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

const (
	sstMagic      uint64 = 0x31545354534d4d31 // "1MMTST1" in little endian
	sstHeaderSize        = 8
	sstFooterSize        = 40
	sstSuffix            = ".sst"
	sstEntryFixed        = 17
)

type sstIndex struct {
	key    string
	offset int64
}

type sstable struct {
	id          uint64
	path        string
	index       []sstIndex
	indexOffset int64
	maxSeq      uint64
	rows        uint64
}

func flushTable(dir string, id uint64, tab *table, blockBytes int) (*sstable, error) {
	return flushEntries(dir, id, tab.snapshot(), blockBytes)
}

func flushEntries(dir string, id uint64, data map[string]entry, blockBytes int) (*sstable, error) {
	if len(data) == 0 {
		return nil, nil
	}
	keys := make([]string, 0, len(data))
	var maxSeq uint64
	for key, ent := range data {
		keys = append(keys, key)
		if ent.seq > maxSeq {
			maxSeq = ent.seq
		}
	}
	sort.Strings(keys)

	path := filepath.Join(dir, fmt.Sprintf("sst-%020d%s", id, sstSuffix))
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()
	bw := bufio.NewWriterSize(f, 1<<20)
	var header [sstHeaderSize]byte
	binary.LittleEndian.PutUint64(header[:], sstMagic)
	if _, err := bw.Write(header[:]); err != nil {
		return nil, err
	}
	offset := int64(sstHeaderSize)
	index := make([]sstIndex, 0, len(keys)/8+1)
	index = append(index, sstIndex{key: keys[0], offset: offset})
	nextIndexAt := offset + int64(blockBytes)
	var entryHeader [recordHeaderBytes]byte
	for _, key := range keys {
		if offset >= nextIndexAt && index[len(index)-1].key != key {
			index = append(index, sstIndex{key: key, offset: offset})
			nextIndexAt = offset + int64(blockBytes)
		}
		ent := data[key]
		bodyLen := 4 + 4 + 8 + 1 + len(key) + len(ent.value)
		binary.LittleEndian.PutUint32(entryHeader[0:4], uint32(bodyLen))
		body := make([]byte, bodyLen)
		binary.LittleEndian.PutUint32(body[0:4], uint32(len(key)))
		binary.LittleEndian.PutUint32(body[4:8], uint32(len(ent.value)))
		binary.LittleEndian.PutUint64(body[8:16], ent.seq)
		if ent.deleted {
			body[16] = 1
		}
		copy(body[17:], key)
		copy(body[17+len(key):], ent.value)
		binary.LittleEndian.PutUint32(entryHeader[4:8], crc32.Checksum(body, crcTable))
		if _, err := bw.Write(entryHeader[:]); err != nil {
			return nil, err
		}
		if _, err := bw.Write(body); err != nil {
			return nil, err
		}
		offset += int64(recordHeaderBytes + bodyLen)
	}
	if err := bw.Flush(); err != nil {
		return nil, err
	}
	indexOffset := offset
	var idxHeader [4]byte
	binary.LittleEndian.PutUint32(idxHeader[:], uint32(len(index)))
	if _, err := bw.Write(idxHeader[:]); err != nil {
		return nil, err
	}
	offset += 4
	for _, item := range index {
		binary.LittleEndian.PutUint32(idxHeader[:], uint32(len(item.key)))
		if _, err := bw.Write(idxHeader[:]); err != nil {
			return nil, err
		}
		if _, err := bw.WriteString(item.key); err != nil {
			return nil, err
		}
		var off [8]byte
		binary.LittleEndian.PutUint64(off[:], uint64(item.offset))
		if _, err := bw.Write(off[:]); err != nil {
			return nil, err
		}
		offset += int64(4 + len(item.key) + 8)
	}
	indexLen := offset - indexOffset
	var footer [sstFooterSize]byte
	binary.LittleEndian.PutUint64(footer[0:8], uint64(indexOffset))
	binary.LittleEndian.PutUint64(footer[8:16], uint64(indexLen))
	binary.LittleEndian.PutUint64(footer[16:24], uint64(len(keys)))
	binary.LittleEndian.PutUint64(footer[24:32], maxSeq)
	binary.LittleEndian.PutUint64(footer[32:40], sstMagic)
	if _, err := bw.Write(footer[:]); err != nil {
		return nil, err
	}
	if err := bw.Flush(); err != nil {
		return nil, err
	}
	if err := f.Sync(); err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp, path); err != nil {
		return nil, err
	}
	if err := syncDir(dir); err != nil {
		return nil, err
	}
	ok = true
	return &sstable{
		id:          id,
		path:        path,
		index:       index,
		indexOffset: indexOffset,
		maxSeq:      maxSeq,
		rows:        uint64(len(keys)),
	}, nil
}

func openSSTable(path string) (*sstable, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() < sstHeaderSize+sstFooterSize {
		return nil, fmt.Errorf("%w: %s: too short", ErrCorruptSST, path)
	}
	var header [sstHeaderSize]byte
	if _, err := io.ReadFull(f, header[:]); err != nil {
		return nil, err
	}
	if binary.LittleEndian.Uint64(header[:]) != sstMagic {
		return nil, fmt.Errorf("%w: %s: bad header", ErrCorruptSST, path)
	}
	var footer [sstFooterSize]byte
	if _, err := f.ReadAt(footer[:], info.Size()-sstFooterSize); err != nil {
		return nil, err
	}
	if binary.LittleEndian.Uint64(footer[32:40]) != sstMagic {
		return nil, fmt.Errorf("%w: %s: bad footer", ErrCorruptSST, path)
	}
	indexOffset := int64(binary.LittleEndian.Uint64(footer[0:8]))
	indexLen := int64(binary.LittleEndian.Uint64(footer[8:16]))
	if indexOffset < sstHeaderSize || indexLen < 4 || indexOffset+indexLen != info.Size()-sstFooterSize {
		return nil, fmt.Errorf("%w: %s: invalid index range", ErrCorruptSST, path)
	}
	idx := make([]byte, indexLen)
	if _, err := f.ReadAt(idx, indexOffset); err != nil {
		return nil, err
	}
	count := int(binary.LittleEndian.Uint32(idx[0:4]))
	pos := 4
	index := make([]sstIndex, 0, count)
	for i := 0; i < count; i++ {
		if pos+4 > len(idx) {
			return nil, fmt.Errorf("%w: %s: truncated index", ErrCorruptSST, path)
		}
		keyLen := int(binary.LittleEndian.Uint32(idx[pos : pos+4]))
		pos += 4
		if keyLen < 0 || pos+keyLen+8 > len(idx) {
			return nil, fmt.Errorf("%w: %s: invalid index entry", ErrCorruptSST, path)
		}
		key := string(idx[pos : pos+keyLen])
		pos += keyLen
		off := int64(binary.LittleEndian.Uint64(idx[pos : pos+8]))
		pos += 8
		index = append(index, sstIndex{key: key, offset: off})
	}
	id, _ := sstID(path)
	return &sstable{
		id:          id,
		path:        path,
		index:       index,
		indexOffset: indexOffset,
		maxSeq:      binary.LittleEndian.Uint64(footer[24:32]),
		rows:        binary.LittleEndian.Uint64(footer[16:24]),
	}, nil
}

func (s *sstable) get(key string) (entry, bool, error) {
	if len(s.index) == 0 {
		return entry{}, false, nil
	}
	lo, hi := 0, len(s.index)
	for lo < hi {
		mid := lo + (hi-lo)/2
		if s.index[mid].key <= key {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo == 0 {
		return entry{}, false, nil
	}
	item := s.index[lo-1]
	end := int64(0)
	if lo < len(s.index) {
		end = s.index[lo].offset
	} else {
		end = s.indexOffset
	}
	f, err := os.Open(s.path)
	if err != nil {
		return entry{}, false, err
	}
	defer f.Close()
	if end <= item.offset {
		return entry{}, false, fmt.Errorf("%w: %s: invalid block range [%d,%d)",
			ErrCorruptSST, s.path, item.offset, end)
	}
	br := bufio.NewReaderSize(io.NewSectionReader(f, item.offset, end-item.offset), 64<<10)
	var recHeader [recordHeaderBytes]byte
	bodyOffset := int64(0)
	for {
		if _, err := io.ReadFull(br, recHeader[:]); err != nil {
			if err == io.EOF || err == io.ErrUnexpectedEOF {
				return entry{}, false, nil
			}
			return entry{}, false, err
		}
		bodyLen := int(binary.LittleEndian.Uint32(recHeader[0:4]))
		if bodyLen < sstEntryFixed {
			return entry{}, false, fmt.Errorf("%w: %s: invalid entry length %d at block offset %d (block [%d,%d))",
				ErrCorruptSST, s.path, bodyLen, bodyOffset, item.offset, end)
		}
		bodyOffset += int64(recordHeaderBytes + bodyLen)
		body := make([]byte, bodyLen)
		if _, err := io.ReadFull(br, body); err != nil {
			return entry{}, false, err
		}
		if crc32.Checksum(body, crcTable) != binary.LittleEndian.Uint32(recHeader[4:8]) {
			return entry{}, false, fmt.Errorf("%w: checksum mismatch", ErrCorruptSST)
		}
		keyLen := int(binary.LittleEndian.Uint32(body[0:4]))
		valueLen := int(binary.LittleEndian.Uint32(body[4:8]))
		if keyLen < 0 || valueLen < 0 || sstEntryFixed+keyLen+valueLen != len(body) {
			return entry{}, false, fmt.Errorf("%w: malformed entry", ErrCorruptSST)
		}
		storedKey := string(body[17 : 17+keyLen])
		if storedKey > key {
			return entry{}, false, nil
		}
		if storedKey == key {
			value := append([]byte(nil), body[17+keyLen:]...)
			return entry{
				seq:     binary.LittleEndian.Uint64(body[8:16]),
				value:   value,
				deleted: body[16]&1 != 0,
			}, true, nil
		}
	}
}

func (s *sstable) scan(fn func(string, entry) error) error {
	f, err := os.Open(s.path)
	if err != nil {
		return err
	}
	defer f.Close()
	br := bufio.NewReaderSize(io.NewSectionReader(f, sstHeaderSize, s.indexOffset-sstHeaderSize), 1<<20)
	var recHeader [recordHeaderBytes]byte
	for {
		if _, err := io.ReadFull(br, recHeader[:]); err != nil {
			if err == io.EOF || err == io.ErrUnexpectedEOF {
				return nil
			}
			return err
		}
		bodyLen := int(binary.LittleEndian.Uint32(recHeader[0:4]))
		if bodyLen < sstEntryFixed {
			return fmt.Errorf("%w: %s: invalid entry length", ErrCorruptSST, s.path)
		}
		body := make([]byte, bodyLen)
		if _, err := io.ReadFull(br, body); err != nil {
			return err
		}
		if crc32.Checksum(body, crcTable) != binary.LittleEndian.Uint32(recHeader[4:8]) {
			return fmt.Errorf("%w: %s: checksum mismatch", ErrCorruptSST, s.path)
		}
		keyLen := int(binary.LittleEndian.Uint32(body[0:4]))
		valueLen := int(binary.LittleEndian.Uint32(body[4:8]))
		if keyLen < 0 || valueLen < 0 || sstEntryFixed+keyLen+valueLen != len(body) {
			return fmt.Errorf("%w: %s: malformed entry", ErrCorruptSST, s.path)
		}
		ent := entry{
			seq:     binary.LittleEndian.Uint64(body[8:16]),
			value:   append([]byte(nil), body[17+keyLen:]...),
			deleted: body[16]&1 != 0,
		}
		if err := fn(string(body[17:17+keyLen]), ent); err != nil {
			return err
		}
	}
}

func listSSTables(dir string) ([]*sstable, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []*sstable
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), sstSuffix) ||
			strings.HasSuffix(ent.Name(), ".tmp") {
			continue
		}
		path := filepath.Join(dir, ent.Name())
		s, err := openSSTable(path)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].id > out[j].id })
	return out, nil
}

func sstID(path string) (uint64, bool) {
	base := filepath.Base(path)
	if !strings.HasPrefix(base, "sst-") || !strings.HasSuffix(base, sstSuffix) {
		return 0, false
	}
	raw := strings.TrimSuffix(strings.TrimPrefix(base, "sst-"), sstSuffix)
	id, err := strconv.ParseUint(raw, 10, 64)
	return id, err == nil
}
