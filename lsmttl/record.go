package lsmttl

import (
	"encoding/binary"
	"fmt"
)

const (
	flagTombstone byte = 1 << 0

	recordHeaderSize = 8 + 1 + 8 + 4 + 4 // seq + flags + expireAt + klen + vlen
)

// Record 是 LSM 中的单条数据项。ExpireAt 为绝对到期时间(unix nano),
// 0 表示永不过期。
type Record struct {
	Seq      uint64
	Key      []byte
	Value    []byte
	ExpireAt int64
	Deleted  bool
}

// Expired 报告该记录在 now 时刻是否已到期。
func (r *Record) Expired(now int64) bool {
	return r.ExpireAt != 0 && r.ExpireAt <= now
}

func encodeRecord(r *Record) []byte {
	buf := make([]byte, recordHeaderSize+len(r.Key)+len(r.Value))
	binary.LittleEndian.PutUint64(buf[0:8], r.Seq)
	var flags byte
	if r.Deleted {
		flags |= flagTombstone
	}
	buf[8] = flags
	binary.LittleEndian.PutUint64(buf[9:17], uint64(r.ExpireAt))
	binary.LittleEndian.PutUint32(buf[17:21], uint32(len(r.Key)))
	binary.LittleEndian.PutUint32(buf[21:25], uint32(len(r.Value)))
	copy(buf[25:], r.Key)
	copy(buf[25+len(r.Key):], r.Value)
	return buf
}

func decodeRecord(buf []byte) (*Record, int, error) {
	if len(buf) < recordHeaderSize {
		return nil, 0, fmt.Errorf("record too short: %d", len(buf))
	}
	r := &Record{
		Seq:      binary.LittleEndian.Uint64(buf[0:8]),
		Deleted:  buf[8]&flagTombstone != 0,
		ExpireAt: int64(binary.LittleEndian.Uint64(buf[9:17])),
	}
	klen := binary.LittleEndian.Uint32(buf[17:21])
	vlen := binary.LittleEndian.Uint32(buf[21:25])
	total := recordHeaderSize + int(klen) + int(vlen)
	if len(buf) < total {
		return nil, 0, fmt.Errorf("record truncated: need %d have %d", total, len(buf))
	}
	r.Key = append([]byte(nil), buf[25:25+klen]...)
	r.Value = append([]byte(nil), buf[25+klen:total]...)
	return r, total, nil
}

// internalKey 用于排序:先按 key 字典序,同 key 按 seq 降序(新版本在前)。
func lessRecord(a, b *Record) bool {
	c := string(a.Key) < string(b.Key)
	if string(a.Key) == string(b.Key) {
		return a.Seq > b.Seq
	}
	return c
}
