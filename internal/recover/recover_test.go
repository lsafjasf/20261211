package recover_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"walmap/internal/corruptmap"
	"walmap/internal/model"
	"walmap/internal/recover"
	"walmap/internal/wal"
)

func setup(t *testing.T, corruptTxn uint64) (*wal.Manifest, string, *model.Report) {
	t.Helper()
	dir := t.TempDir()
	m, err := wal.Generate(wal.GenerateOptions{
		Dir:               dir,
		Transactions:      20,
		GroupsPerTxn:      3,
		PayloadBytes:      96,
		TargetSegmentSize: 4096,
	})
	if err != nil {
		t.Fatal(err)
	}
	if corruptTxn > 0 {
		for _, group := range m.Groups {
			if group.TxnID != corruptTxn {
				continue
			}
			path := filepath.Join(dir, fileFor(m, group.SegmentID))
			f, err := os.OpenFile(path, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			b := []byte{0}
			if _, err := f.ReadAt(b, group.PayloadOffset+3); err != nil {
				f.Close()
				t.Fatal(err)
			}
			b[0] ^= 0xff
			if _, err := f.WriteAt(b, group.PayloadOffset+3); err != nil {
				f.Close()
				t.Fatal(err)
			}
			f.Close()
			break
		}
	}
	report, err := corruptmap.Scan(context.Background(), dir, corruptmap.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return m, dir, report
}

func TestRecoverAllHealthyIsComplete(t *testing.T) {
	m, dir, report := setup(t, 7)
	if report.Summary.HealthyTransactions != len(m.Transactions)-1 {
		t.Fatalf("healthy tx = %d", report.Summary.HealthyTransactions)
	}
	var out bytes.Buffer
	result, err := recover.Recover(context.Background(), dir, report, recover.Selection{AllHealthy: true}, &out)
	if err != nil {
		t.Fatal(err)
	}
	wantGroups := 0
	for _, tx := range m.Transactions {
		if tx.TxnID == 7 {
			continue
		}
		wantGroups += len(tx.Groups)
	}
	if len(result.Groups) != wantGroups {
		t.Fatalf("recovered groups = %d, want %d", len(result.Groups), wantGroups)
	}
	for _, tx := range m.Transactions {
		if tx.TxnID == 7 {
			for _, id := range tx.Groups {
				for _, got := range result.Groups {
					if got.GroupID == id {
						t.Fatalf("corrupt txn group %d was recovered", id)
					}
				}
			}
		}
	}
	wantPayload := expectedPayload(m, func(txn uint64) bool { return txn != 7 })
	if !bytes.Equal(out.Bytes(), wantPayload) {
		t.Fatalf("recovered payload differs: got %d bytes want %d", out.Len(), len(wantPayload))
	}
	if len(result.PartialTransactions) != 0 {
		t.Fatalf("unexpected partial transactions: %v", result.PartialTransactions)
	}
	if result.PayloadBytes != int64(len(wantPayload)) {
		t.Fatalf("payload bytes = %d want %d", result.PayloadBytes, len(wantPayload))
	}
}

func TestRecoverSelectedHealthyTransaction(t *testing.T) {
	m, dir, report := setup(t, 7)
	var out bytes.Buffer
	result, err := recover.Recover(context.Background(), dir, report, recover.Selection{Transactions: []uint64{3}}, &out)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Groups) != 3 || len(result.TransactionIDs) != 1 || result.TransactionIDs[0] != 3 {
		t.Fatalf("unexpected result: %+v", result)
	}
	want := expectedPayload(m, func(txn uint64) bool { return txn == 3 })
	if !bytes.Equal(out.Bytes(), want) {
		t.Fatal("selected transaction payload mismatch")
	}
}

func TestRecoverRejectsCorruptTransaction(t *testing.T) {
	_, dir, report := setup(t, 7)
	var out bytes.Buffer
	_, err := recover.Recover(context.Background(), dir, report, recover.Selection{Transactions: []uint64{7}}, &out)
	if err == nil {
		t.Fatal("expected corrupt transaction to be rejected")
	}
	if out.Len() != 0 {
		t.Fatalf("wrote %d bytes before rejection", out.Len())
	}
}

func TestPhysicalGroupSelectionReportsPartialTransaction(t *testing.T) {
	m, dir, report := setup(t, 7)
	group := m.Transactions[4].Groups[0]
	var out bytes.Buffer
	result, err := recover.Recover(context.Background(), dir, report, recover.Selection{Groups: []uint64{group}}, &out)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Groups) != 1 {
		t.Fatalf("groups = %d", len(result.Groups))
	}
	if len(result.PartialTransactions) != 1 || result.PartialTransactions[0] != 5 {
		t.Fatalf("partial transactions = %v", result.PartialTransactions)
	}
}

func expectedPayload(m *wal.Manifest, keep func(uint64) bool) []byte {
	var out []byte
	for _, group := range m.Groups {
		if keep(group.TxnID) {
			out = append(out, wal.Payload(group.TxnID, group.GroupID, int(group.PayloadLength))...)
		}
	}
	return out
}

func fileFor(m *wal.Manifest, id uint64) string {
	for _, seg := range m.Segments {
		if seg.SegmentID == id {
			return seg.File
		}
	}
	return ""
}
