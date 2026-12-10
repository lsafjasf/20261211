package wal

import (
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
)

type SegmentWriter struct {
	file    *os.File
	path    string
	id      uint64
	baseLSN uint64
	offset  int64
	entries []DirectoryEntryRec
	closed  bool
}

func CreateSegment(dir string, id, baseLSN uint64) (*SegmentWriter, error) {
	name := fmt.Sprintf("wal-%08d.seg", id)
	path := filepath.Join(dir, name)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	var zero [SegmentHeaderLen]byte
	if _, err := f.WriteAt(zero[:], 0); err != nil {
		f.Close()
		return nil, err
	}
	return &SegmentWriter{file: f, path: path, id: id, baseLSN: baseLSN, offset: SegmentHeaderLen}, nil
}

func (w *SegmentWriter) Offset() int64 { return w.offset }

func (w *SegmentWriter) GroupCount() int { return len(w.entries) }

func (w *SegmentWriter) AddGroup(groupID, txnID, firstLSN uint64, recordCount uint32, flags uint32, payload []byte) (DirectoryEntryRec, error) {
	if w.closed {
		return DirectoryEntryRec{}, fmt.Errorf("segment %d already closed", w.id)
	}
	if uint64(len(payload)) > uint64(^uint32(0)) {
		return DirectoryEntryRec{}, fmt.Errorf("group payload too large: %d", len(payload))
	}
	gh := GroupHeaderRec{
		GroupID:     groupID,
		TxnID:       txnID,
		FirstLSN:    firstLSN,
		RecordCount: recordCount,
		PayloadLen:  uint32(len(payload)),
		Flags:       flags,
		PayloadCRC:  CRC(payload),
	}
	var header [GroupHeaderLen]byte
	EncodeGroupHeader(header[:], gh)
	if _, err := w.file.WriteAt(header[:], w.offset); err != nil {
		return DirectoryEntryRec{}, err
	}
	if len(payload) > 0 {
		if _, err := w.file.WriteAt(payload, w.offset+GroupHeaderLen); err != nil {
			return DirectoryEntryRec{}, err
		}
	}
	entry := DirectoryEntryRec{
		GroupID:    groupID,
		TxnID:      txnID,
		Offset:     uint64(w.offset),
		Length:     uint32(GroupHeaderLen + len(payload)),
		PayloadCRC: gh.PayloadCRC,
		Flags:      flags,
	}
	w.entries = append(w.entries, entry)
	w.offset += GroupHeaderLen + int64(len(payload))
	return entry, nil
}

func (w *SegmentWriter) Close() error {
	if w.closed {
		return nil
	}
	w.closed = true
	defer w.file.Close()

	dirOffset := w.offset
	buf := make([]byte, DirectoryEntryLen*1024)
	var dirCRC uint32
	for start := 0; start < len(w.entries); start += 1024 {
		end := start + 1024
		if end > len(w.entries) {
			end = len(w.entries)
		}
		chunk := buf[:(end-start)*DirectoryEntryLen]
		for i := start; i < end; i++ {
			EncodeDirectoryEntry(chunk[(i-start)*DirectoryEntryLen:], w.entries[i])
		}
		if _, err := w.file.WriteAt(chunk, dirOffset+int64(start*DirectoryEntryLen)); err != nil {
			return err
		}
		dirCRC = crcUpdate(dirCRC, chunk)
	}
	dirLength := int64(len(w.entries) * DirectoryEntryLen)
	footer := Footer{
		Version:      Version,
		EntrySize:    DirectoryEntryLen,
		Count:        uint32(len(w.entries)),
		DirOffset:    uint64(dirOffset),
		DirLength:    uint64(dirLength),
		DirectoryCRC: dirCRC,
	}
	var footerBuf [SegmentFooterLen]byte
	EncodeFooter(footerBuf[:], footer)
	if _, err := w.file.WriteAt(footerBuf[:], dirOffset+dirLength); err != nil {
		return err
	}
	header := Header{
		Version:    Version,
		HeaderLen:  SegmentHeaderLen,
		SegmentID:  w.id,
		BaseLSN:    w.baseLSN,
		GroupCount: uint32(len(w.entries)),
	}
	var headerBuf [SegmentHeaderLen]byte
	EncodeHeader(headerBuf[:], header)
	if _, err := w.file.WriteAt(headerBuf[:], 0); err != nil {
		return err
	}
	return w.file.Sync()
}

func crcUpdate(cur uint32, data []byte) uint32 {
	return crc32.Update(cur, Castagnoli, data)
}
