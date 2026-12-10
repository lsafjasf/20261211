package memtable

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func writeRawWAL(t *testing.T, finalized bool, records ...[]byte) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "wal-00000000000000000001.wal")
	buf := make([]byte, walHeaderSize)
	binary.LittleEndian.PutUint64(buf[0:8], walMagic)
	binary.LittleEndian.PutUint64(buf[8:16], 1)
	for _, rec := range records {
		buf = append(buf, rec...)
	}
	if finalized {
		var trailer [walTrailerSize]byte
		binary.LittleEndian.PutUint64(trailer[:], walTrailer)
		buf = append(buf, trailer[:]...)
	}
	if err := os.WriteFile(path, buf, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestFinalizedWALRejectsCorruption(t *testing.T) {
	rec1 := encodeRecord(recordPut, 1, []byte("a"), []byte("one"))
	rec2 := encodeRecord(recordPut, 2, []byte("b"), []byte("two"))
	path := writeRawWAL(t, true, rec1, rec2)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw[walHeaderSize+4] ^= 0xff
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = replayWALFile(path, func(recoveredRecord) error { return nil })
	if !errors.Is(err, ErrCorruptWAL) {
		t.Fatalf("finalized corruption error = %v", err)
	}
}

func TestActiveWALAllowsTornTail(t *testing.T) {
	rec1 := encodeRecord(recordPut, 1, []byte("a"), []byte("one"))
	tail := make([]byte, recordHeaderBytes+recordFixedBytes)
	binary.LittleEndian.PutUint32(tail[0:4], recordFixedBytes)
	path := writeRawWAL(t, false, rec1, tail)
	var got []recoveredRecord
	maxSeq, err := replayWALFile(path, func(rec recoveredRecord) error {
		got = append(got, rec)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if maxSeq != 1 || len(got) != 1 || string(got[0].key) != "a" {
		t.Fatalf("maxSeq=%d records=%d", maxSeq, len(got))
	}
}
