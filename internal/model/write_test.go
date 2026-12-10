package model_test

import (
	"bytes"
	"encoding/json"
	"testing"

	"walmap/internal/model"
)

func TestWriteReportRoundTrip(t *testing.T) {
	report := &model.Report{
		SchemaVersion:  model.SchemaVersion,
		WALDir:         "/tmp/wal",
		GeneratedAt:    "2026-12-11T00:00:00Z",
		DurationMillis: 12.5,
		Segments: []model.Segment{{
			SegmentID: 1,
			File:      "wal-00000001.seg",
			Size:      128,
			Status:    model.StatusHealthy,
			Groups: []model.Group{{
				GroupID: 1,
				TxnID:   1,
				Status:  model.StatusHealthy,
			}},
		}},
		Transactions: []model.Transaction{{
			TxnID:       1,
			Status:      model.StatusHealthy,
			Recoverable: true,
			Groups:      []uint64{1},
		}},
		Summary: model.Summary{SegmentCount: 1, GroupCount: 1, Exact: true},
	}
	var buf bytes.Buffer
	if err := model.WriteReport(&buf, report); err != nil {
		t.Fatal(err)
	}
	var got model.Report
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Summary.GroupCount != 1 || got.Segments[0].Groups[0].TxnID != 1 || got.Transactions[0].Groups[0] != 1 {
		t.Fatalf("round trip mismatch: %+v", got)
	}
}
