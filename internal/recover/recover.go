package recover

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

	"walmap/internal/model"
)

type Selection struct {
	AllHealthy    bool
	Transactions  []uint64
	Segments      []uint64
	Groups        []uint64
	SkipUnhealthy bool
}

type RecoveredGroup struct {
	GroupID       uint64 `json:"group_id"`
	TxnID         uint64 `json:"txn_id"`
	SegmentID     uint64 `json:"segment_id"`
	PayloadOffset int64  `json:"payload_offset"`
	PayloadLength int64  `json:"payload_length"`
}

type Result struct {
	Groups              []RecoveredGroup `json:"groups"`
	TransactionIDs      []uint64         `json:"transaction_ids"`
	PayloadBytes        int64            `json:"payload_bytes"`
	PartialTransactions []uint64         `json:"partial_transactions,omitempty"`
}

func Recover(ctx context.Context, dir string, report *model.Report, sel Selection, out io.Writer) (Result, error) {
	if report == nil {
		return Result{}, errors.New("nil corruption map")
	}
	selected, err := selectGroups(report, sel)
	if err != nil {
		return Result{}, err
	}
	if len(selected) == 0 {
		return Result{TransactionIDs: []uint64{}}, nil
	}
	sort.Slice(selected, func(i, j int) bool { return selected[i].GroupID < selected[j].GroupID })

	segFiles := make(map[uint64]string, len(report.Segments))
	for _, seg := range report.Segments {
		segFiles[seg.SegmentID] = seg.File
	}
	result := Result{Groups: make([]RecoveredGroup, 0, len(selected))}
	txSet := make(map[uint64]struct{})
	var currentFile *os.File
	currentID := uint64(0)
	defer func() {
		if currentFile != nil {
			currentFile.Close()
		}
	}()

	for i, group := range selected {
		if i%1024 == 0 {
			if err := ctx.Err(); err != nil {
				return result, err
			}
		}
		if group.Status != model.StatusHealthy {
			return result, fmt.Errorf("group %d is not healthy", group.GroupID)
		}
		if group.SegmentID != currentID {
			if currentFile != nil {
				currentFile.Close()
			}
			name := segFiles[group.SegmentID]
			if name == "" {
				return result, fmt.Errorf("segment %d is missing from map", group.SegmentID)
			}
			currentFile, err = os.Open(filepath.Join(dir, name))
			if err != nil {
				return result, err
			}
			currentID = group.SegmentID
		}
		reader := io.NewSectionReader(currentFile, group.PayloadOffset, group.PayloadLength)
		written, err := io.CopyN(out, reader, group.PayloadLength)
		if err != nil {
			return result, fmt.Errorf("copy group %d: %w", group.GroupID, err)
		}
		result.Groups = append(result.Groups, RecoveredGroup{
			GroupID:       group.GroupID,
			TxnID:         group.TxnID,
			SegmentID:     group.SegmentID,
			PayloadOffset: group.PayloadOffset,
			PayloadLength: group.PayloadLength,
		})
		result.PayloadBytes += written
		txSet[group.TxnID] = struct{}{}
	}
	result.TransactionIDs = sortedSet(txSet)
	result.PartialTransactions = partialTransactions(report, selected)
	return result, nil
}

func selectGroups(report *model.Report, sel Selection) ([]model.Group, error) {
	if !sel.AllHealthy && len(sel.Transactions) == 0 && len(sel.Segments) == 0 && len(sel.Groups) == 0 {
		return nil, errors.New("no recovery selector provided")
	}
	groups := make(map[uint64]model.Group)
	txByID := make(map[uint64]model.Transaction, len(report.Transactions))
	txGroups := make(map[uint64][]model.Group, len(report.Transactions))
	for _, seg := range report.Segments {
		for _, group := range seg.Groups {
			txGroups[group.TxnID] = append(txGroups[group.TxnID], group)
		}
	}
	for _, tx := range report.Transactions {
		txByID[tx.TxnID] = tx
	}
	addTx := func(id uint64) error {
		tx, ok := txByID[id]
		if !ok {
			return fmt.Errorf("transaction %d is missing from map", id)
		}
		if !tx.Recoverable {
			if sel.SkipUnhealthy {
				return nil
			}
			return fmt.Errorf("transaction %d is not recoverable: %s", id, tx.Status)
		}
		for _, group := range txGroups[id] {
			groups[group.GroupID] = group
		}
		return nil
	}
	if sel.AllHealthy {
		for _, tx := range report.Transactions {
			if tx.Recoverable {
				if err := addTx(tx.TxnID); err != nil {
					return nil, err
				}
			}
		}
	}
	for _, id := range sel.Transactions {
		if err := addTx(id); err != nil {
			return nil, err
		}
	}
	segSet := make(map[uint64]struct{}, len(sel.Segments))
	for _, id := range sel.Segments {
		segSet[id] = struct{}{}
	}
	groupSet := make(map[uint64]struct{}, len(sel.Groups))
	for _, id := range sel.Groups {
		groupSet[id] = struct{}{}
	}
	for _, seg := range report.Segments {
		_, segmentSelected := segSet[seg.SegmentID]
		for _, group := range seg.Groups {
			_, groupSelected := groupSet[group.GroupID]
			if !segmentSelected && !groupSelected {
				continue
			}
			if group.Status != model.StatusHealthy {
				if sel.SkipUnhealthy {
					continue
				}
				return nil, fmt.Errorf("group %d is not healthy", group.GroupID)
			}
			groups[group.GroupID] = group
		}
	}
	for id := range groupSet {
		if _, found := groups[id]; !found && !sel.SkipUnhealthy {
			return nil, fmt.Errorf("group %d is missing or unhealthy", id)
		}
	}
	out := make([]model.Group, 0, len(groups))
	for _, group := range groups {
		out = append(out, group)
	}
	return out, nil
}

func sortedSet(set map[uint64]struct{}) []uint64 {
	out := make([]uint64, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func partialTransactions(report *model.Report, selected []model.Group) []uint64 {
	total := make(map[uint64]int)
	chosen := make(map[uint64]int)
	for _, seg := range report.Segments {
		for _, group := range seg.Groups {
			total[group.TxnID]++
		}
	}
	for _, group := range selected {
		chosen[group.TxnID]++
	}
	out := make([]uint64, 0)
	for id, count := range chosen {
		if count > 0 && count < total[id] {
			out = append(out, id)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}
