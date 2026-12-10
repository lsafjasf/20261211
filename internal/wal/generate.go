package wal

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

type GenerateOptions struct {
	Dir               string
	Transactions      int
	GroupsPerTxn      int
	PayloadBytes      int
	TargetSegmentSize int64
	BaseLSN           uint64
	RecordsPerGroup   uint32
}

type ManifestSegment struct {
	SegmentID uint64 `json:"segment_id"`
	File      string `json:"file"`
	Size      int64  `json:"size"`
	Groups    int    `json:"groups"`
}

type ManifestGroup struct {
	GroupID       uint64 `json:"group_id"`
	TxnID         uint64 `json:"txn_id"`
	SegmentID     uint64 `json:"segment_id"`
	Offset        int64  `json:"offset"`
	Length        int64  `json:"length"`
	PayloadOffset int64  `json:"payload_offset"`
	PayloadLength int64  `json:"payload_length"`
	PayloadCRC    uint32 `json:"payload_crc"`
	Flags         uint32 `json:"flags"`
}

type ManifestTransaction struct {
	TxnID  uint64   `json:"txn_id"`
	Groups []uint64 `json:"groups"`
}

type Manifest struct {
	Dir          string                `json:"dir"`
	Segments     []ManifestSegment     `json:"segments"`
	Groups       []ManifestGroup       `json:"groups"`
	Transactions []ManifestTransaction `json:"transactions"`
}

func Generate(opts GenerateOptions) (*Manifest, error) {
	if opts.Transactions <= 0 || opts.GroupsPerTxn <= 0 || opts.PayloadBytes < 0 {
		return nil, fmt.Errorf("invalid generator options")
	}
	if opts.TargetSegmentSize < 512 {
		opts.TargetSegmentSize = 64 << 20
	}
	if opts.RecordsPerGroup == 0 {
		opts.RecordsPerGroup = 1
	}
	if err := os.MkdirAll(opts.Dir, 0o755); err != nil {
		return nil, err
	}
	if err := removeSegments(opts.Dir); err != nil {
		return nil, err
	}

	m := &Manifest{
		Dir:          opts.Dir,
		Segments:     make([]ManifestSegment, 0, 16),
		Groups:       make([]ManifestGroup, 0, opts.Transactions*opts.GroupsPerTxn),
		Transactions: make([]ManifestTransaction, 0, opts.Transactions),
	}
	var (
		segID       uint64 = 1
		nextGroupID uint64 = 1
		nextLSN     uint64 = 1
		current     *SegmentWriter
	)
	openSegment := func(baseLSN uint64) error {
		var err error
		current, err = CreateSegment(opts.Dir, segID, baseLSN)
		return err
	}
	if err := openSegment(opts.BaseLSN + nextLSN); err != nil {
		return nil, err
	}

	for txn := 1; txn <= opts.Transactions; txn++ {
		tx := ManifestTransaction{TxnID: uint64(txn), Groups: make([]uint64, 0, opts.GroupsPerTxn)}
		for part := 0; part < opts.GroupsPerTxn; part++ {
			flags := uint32(0)
			if part == 0 {
				flags |= FlagBegin
			}
			if part == opts.GroupsPerTxn-1 {
				flags |= FlagCommit
			}
			groupLen := int64(GroupHeaderLen + opts.PayloadBytes)
			need := groupLen + DirectoryEntryLen + SegmentFooterLen
			if current.GroupCount() > 0 && current.Offset()+need+int64(current.GroupCount()+1)*DirectoryEntryLen > opts.TargetSegmentSize {
				if err := current.Close(); err != nil {
					return nil, err
				}
				info, err := os.Stat(current.path)
				if err != nil {
					return nil, err
				}
				m.Segments = append(m.Segments, ManifestSegment{
					SegmentID: current.id,
					File:      filepath.Base(current.path),
					Size:      info.Size(),
					Groups:    current.GroupCount(),
				})
				segID++
				if err := openSegment(opts.BaseLSN + nextLSN); err != nil {
					return nil, err
				}
			}
			payload := Payload(uint64(txn), nextGroupID, opts.PayloadBytes)
			firstLSN := opts.BaseLSN + nextLSN
			entry, err := current.AddGroup(nextGroupID, uint64(txn), firstLSN, opts.RecordsPerGroup, flags, payload)
			if err != nil {
				return nil, err
			}
			m.Groups = append(m.Groups, ManifestGroup{
				GroupID:       nextGroupID,
				TxnID:         uint64(txn),
				SegmentID:     current.id,
				Offset:        int64(entry.Offset),
				Length:        int64(entry.Length),
				PayloadOffset: int64(entry.Offset) + GroupHeaderLen,
				PayloadLength: int64(len(payload)),
				PayloadCRC:    entry.PayloadCRC,
				Flags:         flags,
			})
			tx.Groups = append(tx.Groups, nextGroupID)
			nextGroupID++
			nextLSN += uint64(opts.PayloadBytes + GroupHeaderLen)
		}
		m.Transactions = append(m.Transactions, tx)
	}
	if current != nil {
		if err := current.Close(); err != nil {
			return nil, err
		}
		info, err := os.Stat(current.path)
		if err != nil {
			return nil, err
		}
		m.Segments = append(m.Segments, ManifestSegment{
			SegmentID: current.id,
			File:      filepath.Base(current.path),
			Size:      info.Size(),
			Groups:    current.GroupCount(),
		})
	}
	sort.Slice(m.Segments, func(i, j int) bool { return m.Segments[i].SegmentID < m.Segments[j].SegmentID })
	return m, nil
}

func Payload(txnID, groupID uint64, size int) []byte {
	buf := make([]byte, size)
	for i := range buf {
		buf[i] = byte((txnID*131 + groupID*17 + uint64(i)*7) % 251)
	}
	if size >= 16 {
		for i := 0; i < 8; i++ {
			buf[i] = byte(txnID >> (8 * i))
			buf[8+i] = byte(groupID >> (8 * i))
		}
	}
	return buf
}

func removeSegments(dir string) error {
	matches, err := filepath.Glob(filepath.Join(dir, "wal-*.seg"))
	if err != nil {
		return err
	}
	for _, path := range matches {
		if err := os.Remove(path); err != nil {
			return err
		}
	}
	return nil
}
