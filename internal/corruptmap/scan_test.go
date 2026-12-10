package corruptmap_test

import (
	"context"
	"math/rand"
	"os"
	"path/filepath"
	"testing"

	"walmap/internal/corruptmap"
	"walmap/internal/model"
	"walmap/internal/wal"
)

func fixture(t *testing.T, txns, groupsPerTxn, payload int, segmentBytes int64) (*wal.Manifest, string) {
	t.Helper()
	dir := t.TempDir()
	m, err := wal.Generate(wal.GenerateOptions{
		Dir:               dir,
		Transactions:      txns,
		GroupsPerTxn:      groupsPerTxn,
		PayloadBytes:      payload,
		TargetSegmentSize: segmentBytes,
	})
	if err != nil {
		t.Fatal(err)
	}
	return m, dir
}

func scan(t *testing.T, dir string) *model.Report {
	t.Helper()
	report, err := corruptmap.Scan(context.Background(), dir, corruptmap.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func TestCleanMapHasExactCoverage(t *testing.T) {
	m, dir := fixture(t, 12, 4, 128, 4096)
	report := scan(t, dir)
	if len(report.Segments) < 2 {
		t.Fatalf("expected multiple segments, got %d", len(report.Segments))
	}
	if !report.Summary.Exact {
		t.Fatalf("clean map is not exact: %+v", report.Summary)
	}
	if report.Summary.UnattributedBytes != 0 {
		t.Fatalf("unattributed bytes = %d", report.Summary.UnattributedBytes)
	}
	if report.Summary.GroupCount != len(m.Groups) {
		t.Fatalf("groups = %d, want %d", report.Summary.GroupCount, len(m.Groups))
	}
	if report.Summary.HealthyTransactions != len(m.Transactions) {
		t.Fatalf("healthy tx = %d, want %d", report.Summary.HealthyTransactions, len(m.Transactions))
	}
	if report.Summary.CorruptSegments != 0 {
		t.Fatalf("corrupt segments = %d", report.Summary.CorruptSegments)
	}
	for _, seg := range report.Segments {
		if seg.CoveredBytes != seg.Size {
			t.Fatalf("segment %d coverage %d/%d", seg.SegmentID, seg.CoveredBytes, seg.Size)
		}
		for _, r := range seg.CorruptRanges {
			if r.Kind == model.KindUnattributed {
				t.Fatalf("clean segment has unattributed range: %+v", r)
			}
		}
	}
}

func TestCorruptionLayersMatchGroundTruth(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(t *testing.T, m *wal.Manifest, dir string) map[uint64]bool
	}{
		{
			name: "payload",
			mutate: func(t *testing.T, m *wal.Manifest, dir string) map[uint64]bool {
				target := m.Groups[9]
				flip(t, dir, m, target, target.PayloadOffset+7)
				return map[uint64]bool{target.GroupID: true}
			},
		},
		{
			name: "group_header",
			mutate: func(t *testing.T, m *wal.Manifest, dir string) map[uint64]bool {
				target := m.Groups[7]
				flip(t, dir, m, target, target.Offset+20)
				return map[uint64]bool{target.GroupID: true}
			},
		},
		{
			name: "segment_directory",
			mutate: func(t *testing.T, m *wal.Manifest, dir string) map[uint64]bool {
				seg := scanSegment(t, dir, m.Segments[1].SegmentID)
				flipAbsolute(t, dir, m.Segments[1].File, seg.DirectoryOffset+17)
				return map[uint64]bool{}
			},
		},
		{
			name: "segment_header",
			mutate: func(t *testing.T, m *wal.Manifest, dir string) map[uint64]bool {
				flipAbsolute(t, dir, m.Segments[1].File, 20)
				return map[uint64]bool{}
			},
		},
		{
			name: "segment_footer",
			mutate: func(t *testing.T, m *wal.Manifest, dir string) map[uint64]bool {
				flipAbsolute(t, dir, m.Segments[1].File, m.Segments[1].Size-1)
				return map[uint64]bool{}
			},
		},
		{
			name: "truncated_tail",
			mutate: func(t *testing.T, m *wal.Manifest, dir string) map[uint64]bool {
				last := m.Groups[len(m.Groups)-1]
				path := filepath.Join(dir, fileForSegment(m, last.SegmentID))
				if err := os.Truncate(path, last.Offset+last.Length-5); err != nil {
					t.Fatal(err)
				}
				return map[uint64]bool{last.GroupID: true}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, dir := fixture(t, 12, 4, 128, 4096)
			wantGroups := tc.mutate(t, m, dir)
			report := scan(t, dir)
			assertExact(t, report)
			gotGroups := map[uint64]bool{}
			for _, seg := range report.Segments {
				for _, group := range seg.Groups {
					if group.Status != model.StatusHealthy {
						gotGroups[group.GroupID] = true
					}
				}
			}
			if len(gotGroups) != len(wantGroups) {
				t.Fatalf("corrupt groups = %v, want %v", keys(gotGroups), keys(wantGroups))
			}
			for id := range wantGroups {
				if !gotGroups[id] {
					t.Fatalf("group %d missing from corrupt map: %v", id, keys(gotGroups))
				}
			}
			for id := range gotGroups {
				if !wantGroups[id] {
					t.Fatalf("healthy group %d marked corrupt", id)
				}
			}
			assertTransactionTruth(t, report, m, wantGroups)
		})
	}
}

func TestUnattributedBytesAreReported(t *testing.T) {
	m, dir := fixture(t, 3, 2, 64, 4096)
	path := filepath.Join(dir, m.Segments[0].File)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("orphan")); err != nil {
		t.Fatal(err)
	}
	f.Close()
	report := scan(t, dir)
	if report.Summary.Exact {
		t.Fatal("map with trailing orphan bytes must not be exact")
	}
	if report.Summary.UnattributedBytes == 0 {
		t.Fatal("orphan bytes were not reported")
	}
}

func TestRandomSingleByteCorruptionsRemainExact(t *testing.T) {
	m, dir := fixture(t, 30, 4, 192, 8192)
	perm := rand.New(rand.NewSource(20261211)).Perm(len(m.Groups))
	want := make(map[uint64]bool)
	for i := 0; i < 60; i++ {
		group := m.Groups[perm[i]]
		offset := group.PayloadOffset + int64(i%int(group.PayloadLength))
		if i%3 == 0 {
			offset = group.Offset + int64(i%int(group.Length))
		}
		flipAbsolute(t, dir, fileForSegment(m, group.SegmentID), offset)
		want[group.GroupID] = true
	}
	report := scan(t, dir)
	assertExact(t, report)
	got := make(map[uint64]bool)
	for _, seg := range report.Segments {
		for _, group := range seg.Groups {
			if group.Status != model.StatusHealthy {
				got[group.GroupID] = true
			}
		}
	}
	if len(got) != len(want) {
		t.Fatalf("corrupt groups = %d, want %d", len(got), len(want))
	}
	for id := range want {
		if !got[id] {
			t.Fatalf("group %d missing from map", id)
		}
	}
	assertTransactionTruth(t, report, m, want)
}

func scanSegment(t *testing.T, dir string, id uint64) model.Segment {
	t.Helper()
	report := scan(t, dir)
	for _, seg := range report.Segments {
		if seg.SegmentID == id {
			return seg
		}
	}
	t.Fatalf("segment %d not found", id)
	return model.Segment{}
}

func fileForSegment(m *wal.Manifest, id uint64) string {
	for _, seg := range m.Segments {
		if seg.SegmentID == id {
			return seg.File
		}
	}
	return ""
}

func flip(t *testing.T, dir string, m *wal.Manifest, group wal.ManifestGroup, absolute int64) {
	t.Helper()
	flipAbsolute(t, dir, fileForSegment(m, group.SegmentID), absolute)
}

func flipAbsolute(t *testing.T, dir, file string, offset int64) {
	t.Helper()
	path := filepath.Join(dir, file)
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var b [1]byte
	if _, err := f.ReadAt(b[:], offset); err != nil {
		t.Fatal(err)
	}
	b[0] ^= 0x5a
	if _, err := f.WriteAt(b[:], offset); err != nil {
		t.Fatal(err)
	}
}

func assertExact(t *testing.T, report *model.Report) {
	t.Helper()
	if !report.Summary.Exact || report.Summary.UnattributedBytes != 0 {
		t.Fatalf("map is not exact: summary=%+v", report.Summary)
	}
	for _, seg := range report.Segments {
		if seg.CoveredBytes != seg.Size {
			t.Fatalf("segment %d coverage %d/%d", seg.SegmentID, seg.CoveredBytes, seg.Size)
		}
		for _, r := range seg.CorruptRanges {
			if r.Kind == model.KindUnattributed {
				t.Fatalf("unattributed range: %+v", r)
			}
		}
	}
}

func assertTransactionTruth(t *testing.T, report *model.Report, m *wal.Manifest, corruptGroups map[uint64]bool) {
	t.Helper()
	txByGroup := map[uint64]uint64{}
	for _, group := range m.Groups {
		txByGroup[group.GroupID] = group.TxnID
	}
	corruptTx := map[uint64]bool{}
	for id := range corruptGroups {
		corruptTx[txByGroup[id]] = true
	}
	for _, tx := range report.Transactions {
		want := !corruptTx[tx.TxnID]
		if tx.Recoverable != want {
			t.Fatalf("tx %d recoverable=%v, want %v (status %s)", tx.TxnID, tx.Recoverable, want, tx.Status)
		}
	}
}

func keys(m map[uint64]bool) []uint64 {
	out := make([]uint64, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
