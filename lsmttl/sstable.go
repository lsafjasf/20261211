package lsmttl

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"sort"
)

// SSTable 文件布局:
//
//	[data block: record*]
//	[index: (klen u32, key, offset u64)*]
//	[bloom: blob]
//	[footer: indexOff u64, indexLen u64, bloomOff u64, bloomLen u64,
//	         minExpire u64, maxExpire u64, count u64, magic u64]
const (
	sstFooterSize = 7*8 + 8
	sstMagic      = 0x1e55_7ab1_e000_0001
	indexInterval = 16 // 每 16 条记录一个索引项
)

type sstIndexEntry struct {
	key    []byte
	offset uint64
}

// SSTableMeta 描述一个已落盘文件的元信息。
type SSTableMeta struct {
	Path      string
	Level     int
	Size      int64
	Count     uint64
	MinExpire int64 // 0 表示含无 TTL 记录
	MaxExpire int64
	HasNoTTL  bool
}

type SSTable struct {
	meta  SSTableMeta
	f     *os.File
	index []sstIndexEntry
	bloom *BloomFilter
}

// BuildSSTable 把有序记录写入新 SSTable,返回元数据。
// now 用于统计;过期判定不在此进行(由调用方决定是否预过滤)。
func BuildSSTable(path string, level int, recs []*Record) (*SSTableMeta, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var index []sstIndexEntry
	bloom := NewBloomFilter(len(recs), 0.01)
	var off uint64
	var minExpire, maxExpire int64
	hasNoTTL := false

	for i, r := range recs {
		if i%indexInterval == 0 {
			index = append(index, sstIndexEntry{key: append([]byte(nil), r.Key...), offset: off})
		}
		bloom.Add(r.Key)
		enc := encodeRecord(r)
		if _, err := f.Write(enc); err != nil {
			return nil, err
		}
		off += uint64(len(enc))
		if r.ExpireAt == 0 {
			hasNoTTL = true
		} else {
			if minExpire == 0 || r.ExpireAt < minExpire {
				minExpire = r.ExpireAt
			}
			if r.ExpireAt > maxExpire {
				maxExpire = r.ExpireAt
			}
		}
	}

	indexOff := off
	for _, e := range index {
		var hdr [4]byte
		binary.LittleEndian.PutUint32(hdr[:], uint32(len(e.key)))
		if _, err := f.Write(hdr[:]); err != nil {
			return nil, err
		}
		if _, err := f.Write(e.key); err != nil {
			return nil, err
		}
		var ob [8]byte
		binary.LittleEndian.PutUint64(ob[:], e.offset)
		if _, err := f.Write(ob[:]); err != nil {
			return nil, err
		}
		off += uint64(4 + len(e.key) + 8)
	}
	indexLen := off - indexOff

	bloomOff := off
	bb := bloom.marshal()
	if _, err := f.Write(bb); err != nil {
		return nil, err
	}
	off += uint64(len(bb))

	var footer [sstFooterSize]byte
	binary.LittleEndian.PutUint64(footer[0:8], indexOff)
	binary.LittleEndian.PutUint64(footer[8:16], indexLen)
	binary.LittleEndian.PutUint64(footer[16:24], bloomOff)
	binary.LittleEndian.PutUint64(footer[24:32], uint64(len(bb)))
	binary.LittleEndian.PutUint64(footer[32:40], uint64(minExpire))
	binary.LittleEndian.PutUint64(footer[40:48], uint64(maxExpire))
	binary.LittleEndian.PutUint64(footer[48:56], uint64(len(recs)))
	binary.LittleEndian.PutUint64(footer[56:64], sstMagic)
	if _, err := f.Write(footer[:]); err != nil {
		return nil, err
	}
	if err := f.Sync(); err != nil {
		return nil, err
	}
	return &SSTableMeta{
		Path: path, Level: level, Size: int64(off) + sstFooterSize,
		Count: uint64(len(recs)), MinExpire: minExpire, MaxExpire: maxExpire,
		HasNoTTL: hasNoTTL,
	}, nil
}

// OpenSSTable 打开已有 SSTable,加载索引与布隆过滤器。
func OpenSSTable(path string, level int) (*SSTable, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if st.Size() < sstFooterSize {
		f.Close()
		return nil, fmt.Errorf("sstable too small: %s", path)
	}
	var footer [sstFooterSize]byte
	if _, err := f.ReadAt(footer[:], st.Size()-sstFooterSize); err != nil {
		f.Close()
		return nil, err
	}
	if binary.LittleEndian.Uint64(footer[56:64]) != sstMagic {
		f.Close()
		return nil, fmt.Errorf("bad magic: %s", path)
	}
	indexOff := binary.LittleEndian.Uint64(footer[0:8])
	indexLen := binary.LittleEndian.Uint64(footer[8:16])
	bloomOff := binary.LittleEndian.Uint64(footer[16:24])
	bloomLen := binary.LittleEndian.Uint64(footer[24:32])

	ibuf := make([]byte, indexLen)
	if _, err := f.ReadAt(ibuf, int64(indexOff)); err != nil {
		f.Close()
		return nil, err
	}
	var index []sstIndexEntry
	for pos := 0; pos < len(ibuf); {
		klen := binary.LittleEndian.Uint32(ibuf[pos:])
		pos += 4
		key := append([]byte(nil), ibuf[pos:pos+int(klen)]...)
		pos += int(klen)
		off := binary.LittleEndian.Uint64(ibuf[pos:])
		pos += 8
		index = append(index, sstIndexEntry{key: key, offset: off})
	}

	bbuf := make([]byte, bloomLen)
	if _, err := f.ReadAt(bbuf, int64(bloomOff)); err != nil {
		f.Close()
		return nil, err
	}
	return &SSTable{
		meta: SSTableMeta{
			Path: path, Level: level, Size: st.Size(),
			Count:     binary.LittleEndian.Uint64(footer[48:56]),
			MinExpire: int64(binary.LittleEndian.Uint64(footer[32:40])),
			MaxExpire: int64(binary.LittleEndian.Uint64(footer[40:48])),
		},
		f: f, index: index, bloom: unmarshalBloom(bbuf),
	}, nil
}

func (t *SSTable) Meta() SSTableMeta { return t.meta }

func (t *SSTable) Close() error { return t.f.Close() }

// Get 查找 key 的最新记录;未找到返回 (nil, nil)。
func (t *SSTable) Get(key []byte) (*Record, error) {
	if !t.bloom.MayContain(key) {
		return nil, nil
	}
	// 稀疏索引二分:找到最后一个 key <= target 的索引项
	i := sort.Search(len(t.index), func(i int) bool {
		return bytes.Compare(t.index[i].key, key) > 0
	})
	if i == 0 {
		return nil, nil
	}
	start := t.index[i-1].offset
	// 从 start 顺序扫描至多 indexInterval 条
	buf := make([]byte, 64*1024)
	n, err := t.f.ReadAt(buf, int64(start))
	if err != nil && n == 0 {
		return nil, err
	}
	buf = buf[:n]
	var best *Record
	for scanned := 0; scanned < indexInterval && len(buf) >= recordHeaderSize; scanned++ {
		rec, consumed, err := decodeRecord(buf)
		if err != nil {
			break
		}
		buf = buf[consumed:]
		cmp := bytes.Compare(rec.Key, key)
		if cmp > 0 {
			break
		}
		if cmp == 0 && (best == nil || rec.Seq > best.Seq) {
			best = rec
		}
	}
	return best, nil
}

// ScanAll 顺序读出全部记录(压缩用)。
func (t *SSTable) ScanAll() ([]*Record, error) {
	data, err := os.ReadFile(t.meta.Path)
	if err != nil {
		return nil, err
	}
	// 数据区在索引之前
	dataEnd := len(data) - sstFooterSize
	indexOff := binary.LittleEndian.Uint64(data[dataEnd : dataEnd+8])
	data = data[:indexOff]
	var recs []*Record
	for len(data) >= recordHeaderSize {
		rec, consumed, err := decodeRecord(data)
		if err != nil {
			return nil, err
		}
		recs = append(recs, rec)
		data = data[consumed:]
	}
	return recs, nil
}
