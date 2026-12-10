package model

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
)

func WriteReport(w io.Writer, report *Report) error {
	bw := bufio.NewWriterSize(w, 256<<10)
	write := func(parts ...string) error {
		for _, part := range parts {
			if _, err := bw.WriteString(part); err != nil {
				return err
			}
		}
		return nil
	}
	dirJSON, _ := json.Marshal(report.WALDir)
	generatedJSON, _ := json.Marshal(report.GeneratedAt)
	if err := write(`{"schema_version":`, strconv.Itoa(report.SchemaVersion),
		`,"wal_dir":`, string(dirJSON),
		`,"generated_at":`, string(generatedJSON),
		`,"duration_ms":`, strconv.FormatFloat(report.DurationMillis, 'f', 3, 64),
		`,"segments":[`); err != nil {
		return err
	}
	for i := range report.Segments {
		if i > 0 {
			if err := write(","); err != nil {
				return err
			}
		}
		if err := writeSegment(&write, &report.Segments[i]); err != nil {
			return err
		}
	}
	if err := write(`],"transactions":[`); err != nil {
		return err
	}
	for i := range report.Transactions {
		if i > 0 {
			if err := write(","); err != nil {
				return err
			}
		}
		if err := writeTransaction(&write, &report.Transactions[i]); err != nil {
			return err
		}
	}
	summary, err := json.Marshal(&report.Summary)
	if err != nil {
		return err
	}
	if err := write(`],"summary":`, string(summary), "}\n"); err != nil {
		return err
	}
	if err := bw.Flush(); err != nil {
		return fmt.Errorf("flush report: %w", err)
	}
	return nil
}

func writeSegment(write *func(...string) error, seg *Segment) error {
	fileJSON, _ := json.Marshal(seg.File)
	statusJSON, _ := json.Marshal(seg.Status)
	if err := (*write)(`{"segment_id":`, strconv.FormatUint(seg.SegmentID, 10),
		`,"file":`, string(fileJSON),
		`,"size":`, strconv.FormatInt(seg.Size, 10),
		`,"status":`, string(statusJSON),
		`,"base_lsn":`, strconv.FormatUint(seg.BaseLSN, 10),
		`,"header_valid":`, strconv.FormatBool(seg.HeaderValid),
		`,"directory_valid":`, strconv.FormatBool(seg.DirectoryValid),
		`,"footer_valid":`, strconv.FormatBool(seg.FooterValid),
		`,"groups":[`); err != nil {
		return err
	}
	for i := range seg.Groups {
		if i > 0 {
			if err := (*write)(","); err != nil {
				return err
			}
		}
		if err := writeJSONValue(write, &seg.Groups[i]); err != nil {
			return err
		}
	}
	if err := (*write)(`],"corrupt_ranges":[`); err != nil {
		return err
	}
	for i := range seg.CorruptRanges {
		if i > 0 {
			if err := (*write)(","); err != nil {
				return err
			}
		}
		if err := writeJSONValue(write, &seg.CorruptRanges[i]); err != nil {
			return err
		}
	}
	return (*write)(`],"covered_bytes":`, strconv.FormatInt(seg.CoveredBytes, 10),
		`,"unattributed_bytes":`, strconv.FormatInt(seg.Unattributed, 10),
		`,"group_count":`, strconv.Itoa(seg.GroupCount),
		`,"healthy_groups":`, strconv.Itoa(seg.HealthyGroups),
		`,"corrupt_groups":`, strconv.Itoa(seg.CorruptGroups),
		`,"directory_offset":`, strconv.FormatInt(seg.DirectoryOffset, 10),
		`,"directory_length":`, strconv.FormatInt(seg.DirectoryLength, 10), "}")
}

func writeTransaction(write *func(...string) error, tx *Transaction) error {
	statusJSON, _ := json.Marshal(tx.Status)
	if err := (*write)(`{"txn_id":`, strconv.FormatUint(tx.TxnID, 10),
		`,"status":`, string(statusJSON),
		`,"recoverable":`, strconv.FormatBool(tx.Recoverable),
		`,"groups":[`); err != nil {
		return err
	}
	if err := writeUint64Slice(write, tx.Groups); err != nil {
		return err
	}
	if err := (*write)(`],"corrupt_groups":[`); err != nil {
		return err
	}
	if err := writeUint64Slice(write, tx.CorruptGroups); err != nil {
		return err
	}
	if err := (*write)(`],"reasons":[`); err != nil {
		return err
	}
	for i := range tx.Reasons {
		if i > 0 {
			if err := (*write)(","); err != nil {
				return err
			}
		}
		if err := writeJSONValue(write, &tx.Reasons[i]); err != nil {
			return err
		}
	}
	return (*write)(`],"first_segment_id":`, strconv.FormatUint(tx.FirstSegmentID, 10),
		`,"last_segment_id":`, strconv.FormatUint(tx.LastSegmentID, 10),
		`,"bytes":`, strconv.FormatInt(tx.Bytes, 10), "}")
}

func writeUint64Slice(write *func(...string) error, values []uint64) error {
	for i, value := range values {
		if i > 0 {
			if err := (*write)(","); err != nil {
				return err
			}
		}
		if err := (*write)(strconv.FormatUint(value, 10)); err != nil {
			return err
		}
	}
	return nil
}

func writeJSONValue(write *func(...string) error, value any) error {
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return (*write)(string(encoded))
}
