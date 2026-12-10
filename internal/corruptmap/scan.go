package corruptmap

import (
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"walmap/internal/model"
	"walmap/internal/wal"
)

const (
	defaultMaxGroups     = 2_000_000
	defaultMaxDirBytes   = 128 << 20
	scratchSize          = 256 << 10
	contextCheckInterval = 1024
)

var ErrMapTooLarge = errors.New("corrupt map exceeds configured metadata limit")

type Options struct {
	MaxGroups        int
	MaxDirectorySize int64
}

func Scan(ctx context.Context, dir string, opts Options) (*model.Report, error) {
	if opts.MaxGroups <= 0 {
		opts.MaxGroups = defaultMaxGroups
	}
	if opts.MaxDirectorySize <= 0 {
		opts.MaxDirectorySize = defaultMaxDirBytes
	}
	started := time.Now()
	files, err := filepath.Glob(filepath.Join(dir, "wal-*.seg"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	if len(files) == 0 {
		return nil, fmt.Errorf("no wal-*.seg files in %s", dir)
	}

	report := &model.Report{
		SchemaVersion: model.SchemaVersion,
		WALDir:        dir,
		Segments:      make([]model.Segment, 0, len(files)),
	}
	totalGroups := 0
	for _, path := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		seg, _, err := scanSegment(ctx, path, opts)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Base(path), err)
		}
		if len(report.Segments) > 0 && seg.SegmentID <= report.Segments[len(report.Segments)-1].SegmentID {
			seg.CorruptRanges = append(seg.CorruptRanges, model.ByteRange{
				Offset: 0,
				Length: seg.Size,
				Kind:   model.KindSegmentHeader,
				Reason: "segment ids are not strictly increasing",
			})
			seg.Status = model.StatusCorrupt
		}
		report.Segments = append(report.Segments, seg)
		totalGroups += seg.GroupCount
		if totalGroups > opts.MaxGroups {
			return nil, ErrMapTooLarge
		}
	}
	report.Transactions = buildTransactions(report.Segments)
	finalizeReport(report)
	report.DurationMillis = float64(time.Since(started).Nanoseconds()) / 1e6
	report.GeneratedAt = time.Now().UTC().Format(time.RFC3339Nano)
	return report, nil
}

func scanSegment(ctx context.Context, path string, opts Options) (model.Segment, []model.Group, error) {
	f, err := os.Open(path)
	if err != nil {
		return model.Segment{}, nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return model.Segment{}, nil, err
	}
	seg := model.Segment{File: filepath.Base(path), Size: info.Size(), Status: model.StatusHealthy}
	seg.SegmentID = segmentIDFromName(seg.File)
	if info.Size() < wal.SegmentHeaderLen {
		seg.Status = model.StatusCorrupt
		seg.CorruptRanges = append(seg.CorruptRanges, model.ByteRange{
			Offset: 0, Length: info.Size(), Kind: model.KindSegmentHeader, Reason: "file shorter than segment header",
		})
		seg.Unattributed = info.Size()
		return seg, nil, nil
	}

	var headerBuf [wal.SegmentHeaderLen]byte
	if _, err := f.ReadAt(headerBuf[:], 0); err == nil {
		if header, err := wal.DecodeHeader(headerBuf[:]); err == nil {
			seg.HeaderValid = true
			seg.SegmentID = header.SegmentID
			seg.BaseLSN = header.BaseLSN
		} else {
			seg.CorruptRanges = append(seg.CorruptRanges, model.ByteRange{
				Offset: 0, Length: wal.SegmentHeaderLen, Kind: model.KindSegmentHeader, Reason: err.Error(),
			})
		}
	}
	seg.Status = model.StatusHealthy

	footerArea := info.Size() - wal.SegmentFooterLen
	var footerBuf [wal.SegmentFooterLen]byte
	footerMagic := false
	var footer wal.Footer
	footerValid := false
	if footerArea >= wal.SegmentHeaderLen {
		if _, err := f.ReadAt(footerBuf[:], footerArea); err == nil {
			footerMagic = string(footerBuf[0:8]) == string(wal.FooterMagic[:])
			if footerMagic {
				footer = wal.DecodeFooterFields(footerBuf[:])
				if parsed, err := wal.DecodeFooter(footerBuf[:]); err == nil {
					footer = parsed
					footerValid = true
				}
			}
		}
	}
	if !seg.HeaderValid || !footerValid {
		seg.Status = model.StatusCorrupt
	}
	if !footerValid && footerMagic {
		seg.CorruptRanges = append(seg.CorruptRanges, model.ByteRange{
			Offset: footerArea, Length: wal.SegmentFooterLen, Kind: model.KindSegmentFooter, Reason: "segment footer checksum or fields invalid",
		})
	}

	dataLimit := info.Size()
	directoryOffset, directoryLength := int64(-1), int64(-1)
	if footerMagic {
		if footer.DirOffset >= wal.SegmentHeaderLen && footer.DirOffset <= uint64(footerArea) {
			directoryOffset = int64(footer.DirOffset)
			dataLimit = directoryOffset
			directoryLength = footerArea - directoryOffset
		}
	}

	var entries []wal.DirectoryEntryRec
	if footerValid && directoryOffset >= 0 {
		expectedLen := int64(footer.Count) * wal.DirectoryEntryLen
		if uint64(expectedLen) == footer.DirLength && expectedLen <= opts.MaxDirectorySize {
			dirData := make([]byte, expectedLen)
			if _, err := f.ReadAt(dirData, directoryOffset); err == nil && crc32.Checksum(dirData, wal.Castagnoli) == footer.DirectoryCRC {
				entries = make([]wal.DirectoryEntryRec, 0, footer.Count)
				for i := uint32(0); i < footer.Count; i++ {
					entry, err := wal.DecodeDirectoryEntry(dirData[int64(i)*wal.DirectoryEntryLen:])
					if err != nil {
						entries = nil
						break
					}
					entries = append(entries, entry)
				}
				if uint32(len(entries)) == footer.Count {
					seg.DirectoryValid = true
				}
			}
		}
		if !seg.DirectoryValid {
			reason := "segment directory checksum or bounds invalid"
			if directoryLength >= 0 {
				seg.CorruptRanges = append(seg.CorruptRanges, model.ByteRange{
					Offset: directoryOffset, Length: directoryLength, Kind: model.KindSegmentDirectory, Reason: reason,
				})
			}
		}
	}
	seg.DirectoryOffset = directoryOffset
	seg.DirectoryLength = directoryLength
	seg.FooterValid = footerValid

	scratch := make([]byte, scratchSize)
	var groups []model.Group
	if seg.DirectoryValid {
		groups, err = scanDirectory(ctx, f, &seg, entries, dataLimit, scratch)
	} else {
		groups, err = scanSequential(ctx, f, &seg, dataLimit, scratch)
	}
	if err != nil {
		return model.Segment{}, nil, err
	}
	if len(groups) > opts.MaxGroups {
		return model.Segment{}, nil, ErrMapTooLarge
	}
	seg.Groups = groups
	seg.GroupCount = len(groups)
	for _, group := range groups {
		if group.Status == model.StatusHealthy {
			seg.HealthyGroups++
		} else {
			seg.CorruptGroups++
		}
	}
	if seg.CorruptGroups > 0 || len(seg.CorruptRanges) > 0 {
		seg.Status = model.StatusCorrupt
	}
	finalizeCoverage(&seg)
	if seg.Unattributed > 0 {
		seg.Status = model.StatusCorrupt
	}
	return seg, groups, nil
}

func segmentIDFromName(name string) uint64 {
	var id uint64
	if _, err := fmt.Sscanf(strings.TrimSuffix(strings.TrimPrefix(name, "wal-"), ".seg"), "%d", &id); err != nil {
		return 0
	}
	return id
}

func readCrc(f *os.File, offset, length int64, scratch []byte) (uint32, error) {
	if length == 0 {
		return 0, nil
	}
	if length < 0 {
		return 0, errors.New("negative crc range")
	}
	var sum uint32
	remaining := length
	off := offset
	for remaining > 0 {
		n := int64(len(scratch))
		if n > remaining {
			n = remaining
		}
		read, err := f.ReadAt(scratch[:n], off)
		if read > 0 {
			sum = crc32.Update(sum, wal.Castagnoli, scratch[:read])
		}
		if err != nil {
			if err == io.EOF && int64(read) == n {
				err = nil
			} else {
				return 0, err
			}
		}
		off += int64(read)
		remaining -= int64(read)
	}
	return sum, nil
}

func scanDirectory(ctx context.Context, f *os.File, seg *model.Segment, entries []wal.DirectoryEntryRec, dataLimit int64, scratch []byte) ([]model.Group, error) {
	sort.Slice(entries, func(i, j int) bool { return entries[i].Offset < entries[j].Offset })
	groups := make([]model.Group, 0, len(entries))
	for i, entry := range entries {
		if i%contextCheckInterval == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		offset := int64(entry.Offset)
		length := int64(entry.Length)
		if offset < wal.SegmentHeaderLen || offset > dataLimit || length < wal.GroupHeaderLen || offset+length > dataLimit {
			seg.CorruptRanges = append(seg.CorruptRanges, model.ByteRange{
				Offset: max64(0, min64(offset, seg.Size)),
				Length: max64(0, min64(length, seg.Size-max64(0, offset))),
				Kind:   model.KindGroupHeader,
				Reason: "directory entry range is invalid",
			})
			continue
		}
		group := model.Group{
			GroupID:       entry.GroupID,
			TxnID:         entry.TxnID,
			SegmentID:     seg.SegmentID,
			Offset:        offset,
			Length:        length,
			PayloadOffset: offset + wal.GroupHeaderLen,
			PayloadLength: length - wal.GroupHeaderLen,
			Flags:         entry.Flags,
			Status:        model.StatusHealthy,
		}
		if group.TxnID == 0 || group.GroupID == 0 {
			group.Status = model.StatusCorrupt
			group.Reasons = append(group.Reasons, "group has no attributable transaction")
		}
		var headerBuf [wal.GroupHeaderLen]byte
		header, headerErr := wal.GroupHeaderRec{}, errors.New("group header unreadable")
		if _, err := f.ReadAt(headerBuf[:], offset); err == nil {
			header, headerErr = wal.DecodeGroupHeader(headerBuf[:])
		}
		switch {
		case headerErr != nil:
			group.Status = model.StatusCorrupt
			group.Reasons = append(group.Reasons, headerErr.Error())
			seg.CorruptRanges = append(seg.CorruptRanges, model.ByteRange{
				Offset: offset, Length: wal.GroupHeaderLen, Kind: model.KindGroupHeader, Reason: headerErr.Error(),
			})
		default:
			group.FirstLSN = header.FirstLSN
			group.RecordCount = header.RecordCount
			if header.GroupID != entry.GroupID || header.TxnID != entry.TxnID || header.PayloadCRC != entry.PayloadCRC ||
				int64(header.PayloadLen)+wal.GroupHeaderLen != length || header.Flags != entry.Flags {
				group.Status = model.StatusCorrupt
				group.Reasons = append(group.Reasons, "group header disagrees with segment directory")
				seg.CorruptRanges = append(seg.CorruptRanges, model.ByteRange{
					Offset: offset, Length: wal.GroupHeaderLen, Kind: model.KindGroupHeader, Reason: "header/directory mismatch",
				})
			}
		}
		payloadCRC, err := readCrc(f, group.PayloadOffset, group.PayloadLength, scratch)
		if err != nil {
			group.Status = model.StatusCorrupt
			group.Reasons = append(group.Reasons, "cannot read group payload")
			seg.CorruptRanges = append(seg.CorruptRanges, model.ByteRange{
				Offset: group.PayloadOffset, Length: group.PayloadLength, Kind: model.KindGroupData, Reason: err.Error(),
			})
		} else if payloadCRC != entry.PayloadCRC {
			group.Status = model.StatusCorrupt
			group.Reasons = append(group.Reasons, "group payload checksum mismatch")
			seg.CorruptRanges = append(seg.CorruptRanges, model.ByteRange{
				Offset: group.PayloadOffset, Length: group.PayloadLength, Kind: model.KindGroupData, Reason: "payload checksum mismatch",
			})
		}
		groups = append(groups, group)
	}
	return groups, nil
}

func scanSequential(ctx context.Context, f *os.File, seg *model.Segment, limit int64, scratch []byte) ([]model.Group, error) {
	offset := int64(wal.SegmentHeaderLen)
	groups := make([]model.Group, 0, 64)
	for offset+wal.GroupHeaderLen <= limit {
		if len(groups)%contextCheckInterval == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		var headerBuf [wal.GroupHeaderLen]byte
		if _, err := f.ReadAt(headerBuf[:], offset); err != nil {
			break
		}
		header, err := wal.DecodeGroupHeader(headerBuf[:])
		if err != nil {
			break
		}
		length := int64(wal.GroupHeaderLen) + int64(header.PayloadLen)
		if length < wal.GroupHeaderLen || offset+length > limit {
			group := model.Group{
				GroupID:       header.GroupID,
				TxnID:         header.TxnID,
				SegmentID:     seg.SegmentID,
				Offset:        offset,
				Length:        limit - offset,
				PayloadOffset: offset + wal.GroupHeaderLen,
				PayloadLength: max64(0, limit-offset-wal.GroupHeaderLen),
				FirstLSN:      header.FirstLSN,
				RecordCount:   header.RecordCount,
				Flags:         header.Flags,
				Status:        model.StatusCorrupt,
				Reasons:       []string{"record group is truncated"},
			}
			groups = append(groups, group)
			seg.CorruptRanges = append(seg.CorruptRanges, model.ByteRange{
				Offset: offset, Length: limit - offset, Kind: model.KindGroupData, Reason: "record group is truncated",
			})
			offset = limit
			break
		}
		group := model.Group{
			GroupID:       header.GroupID,
			TxnID:         header.TxnID,
			SegmentID:     seg.SegmentID,
			Offset:        offset,
			Length:        length,
			PayloadOffset: offset + wal.GroupHeaderLen,
			PayloadLength: int64(header.PayloadLen),
			FirstLSN:      header.FirstLSN,
			RecordCount:   header.RecordCount,
			Flags:         header.Flags,
			Status:        model.StatusHealthy,
		}
		if group.TxnID == 0 || group.GroupID == 0 {
			group.Status = model.StatusCorrupt
			group.Reasons = append(group.Reasons, "group has no attributable transaction")
		}
		payloadCRC, crcErr := readCrc(f, group.PayloadOffset, group.PayloadLength, scratch)
		if crcErr != nil {
			group.Status = model.StatusCorrupt
			group.Reasons = append(group.Reasons, "cannot read group payload")
			seg.CorruptRanges = append(seg.CorruptRanges, model.ByteRange{
				Offset: group.PayloadOffset, Length: group.PayloadLength, Kind: model.KindGroupData, Reason: crcErr.Error(),
			})
		} else if payloadCRC != header.PayloadCRC {
			group.Status = model.StatusCorrupt
			group.Reasons = append(group.Reasons, "group payload checksum mismatch")
			seg.CorruptRanges = append(seg.CorruptRanges, model.ByteRange{
				Offset: group.PayloadOffset, Length: group.PayloadLength, Kind: model.KindGroupData, Reason: "payload checksum mismatch",
			})
		}
		groups = append(groups, group)
		offset += length
	}
	return groups, nil
}

type interval struct {
	start int64
	end   int64
}

func finalizeCoverage(seg *model.Segment) {
	intervals := make([]interval, 0, len(seg.Groups)+4)
	add := func(start, end int64) {
		start = max64(0, start)
		end = min64(seg.Size, end)
		if start < end {
			intervals = append(intervals, interval{start: start, end: end})
		}
	}
	if seg.Size >= wal.SegmentHeaderLen {
		add(0, wal.SegmentHeaderLen)
	}
	for _, group := range seg.Groups {
		add(group.Offset, group.Offset+group.Length)
	}
	if seg.DirectoryOffset >= 0 && seg.Size >= wal.SegmentFooterLen {
		add(seg.DirectoryOffset, seg.Size-wal.SegmentFooterLen)
		add(seg.Size-wal.SegmentFooterLen, seg.Size)
	}
	if seg.FooterValid || len(seg.CorruptRanges) > 0 {
		for _, r := range seg.CorruptRanges {
			if r.Kind == model.KindSegmentFooter && r.Offset >= 0 {
				add(r.Offset, r.Offset+r.Length)
			}
		}
	}
	sort.Slice(intervals, func(i, j int) bool {
		if intervals[i].start == intervals[j].start {
			return intervals[i].end < intervals[j].end
		}
		return intervals[i].start < intervals[j].start
	})
	merged := make([]interval, 0, len(intervals))
	for _, cur := range intervals {
		if len(merged) == 0 || cur.start > merged[len(merged)-1].end {
			merged = append(merged, cur)
			continue
		}
		if cur.end > merged[len(merged)-1].end {
			merged[len(merged)-1].end = cur.end
		}
	}
	covered := int64(0)
	prev := int64(0)
	for _, cur := range merged {
		covered += cur.end - cur.start
		if cur.start > prev {
			seg.CorruptRanges = append(seg.CorruptRanges, model.ByteRange{
				Offset: prev, Length: cur.start - prev, Kind: model.KindUnattributed,
				Reason: "bytes are not covered by a segment header, group, directory, or footer",
			})
		}
		prev = cur.end
	}
	if prev < seg.Size {
		seg.CorruptRanges = append(seg.CorruptRanges, model.ByteRange{
			Offset: prev, Length: seg.Size - prev, Kind: model.KindUnattributed,
			Reason: "trailing bytes are not covered by the WAL layout",
		})
	}
	seg.CoveredBytes = covered
	seg.Unattributed = seg.Size - covered
}

func buildTransactions(segments []model.Segment) []model.Transaction {
	type txAcc struct {
		tx         model.Transaction
		firstID    uint64
		lastID     uint64
		firstFlags uint32
		lastFlags  uint32
	}
	accs := make(map[uint64]*txAcc)
	for _, segment := range segments {
		for _, group := range segment.Groups {
			if group.TxnID == 0 {
				continue
			}
			acc := accs[group.TxnID]
			if acc == nil {
				acc = &txAcc{
					tx: model.Transaction{TxnID: group.TxnID, Status: model.StatusHealthy},
				}
				accs[group.TxnID] = acc
			}
			if len(acc.tx.Groups) == 0 || group.GroupID < acc.firstID {
				acc.firstID = group.GroupID
				acc.firstFlags = group.Flags
			}
			if len(acc.tx.Groups) == 0 || group.GroupID > acc.lastID {
				acc.lastID = group.GroupID
				acc.lastFlags = group.Flags
			}
			acc.tx.Groups = append(acc.tx.Groups, group.GroupID)
			acc.tx.Bytes += group.PayloadLength
			if acc.tx.FirstSegmentID == 0 || group.SegmentID < acc.tx.FirstSegmentID {
				acc.tx.FirstSegmentID = group.SegmentID
			}
			if group.SegmentID > acc.tx.LastSegmentID {
				acc.tx.LastSegmentID = group.SegmentID
			}
			if group.Status != model.StatusHealthy {
				acc.tx.Status = model.StatusCorrupt
				acc.tx.CorruptGroups = append(acc.tx.CorruptGroups, group.GroupID)
				for _, reason := range group.Reasons {
					acc.tx.Reasons = appendUnique(acc.tx.Reasons, reason)
				}
			}
		}
	}
	out := make([]model.Transaction, 0, len(accs))
	for _, acc := range accs {
		if acc.tx.Status == model.StatusHealthy {
			if acc.firstFlags&wal.FlagBegin == 0 {
				acc.tx.Status = model.StatusIncomplete
				acc.tx.Reasons = appendUnique(acc.tx.Reasons, "transaction has no begin group")
			} else if acc.lastFlags&wal.FlagCommit == 0 {
				acc.tx.Status = model.StatusIncomplete
				acc.tx.Reasons = appendUnique(acc.tx.Reasons, "transaction has no commit group")
			}
		}
		acc.tx.Recoverable = acc.tx.Status == model.StatusHealthy
		out = append(out, acc.tx)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TxnID < out[j].TxnID })
	return out
}

func finalizeReport(report *model.Report) {
	var summary model.Summary
	for _, seg := range report.Segments {
		summary.SegmentCount++
		summary.TotalBytes += seg.Size
		summary.CoveredBytes += seg.CoveredBytes
		summary.UnattributedBytes += seg.Unattributed
		summary.GroupCount += seg.GroupCount
		summary.HealthyGroups += seg.HealthyGroups
		summary.CorruptGroups += seg.CorruptGroups
		for _, group := range seg.Groups {
			if group.TxnID == 0 || group.GroupID == 0 {
				summary.UnknownGroups++
			}
		}
		if seg.Status == model.StatusHealthy {
			summary.HealthySegments++
		} else {
			summary.CorruptSegments++
		}
	}
	summary.TransactionCount = len(report.Transactions)
	for _, tx := range report.Transactions {
		if tx.Recoverable {
			summary.HealthyTransactions++
		} else {
			summary.CorruptTransactions++
		}
	}
	summary.Exact = summary.UnattributedBytes == 0 && summary.CoveredBytes == summary.TotalBytes && summary.UnknownGroups == 0
	report.Summary = summary
}

func appendUnique(dst []string, value string) []string {
	for _, existing := range dst {
		if existing == value {
			return dst
		}
	}
	return append(dst, value)
}

func min64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
