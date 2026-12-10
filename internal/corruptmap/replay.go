package corruptmap

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"walmap/internal/model"
)

type ReplayResult struct {
	Bytes    int64         `json:"bytes"`
	Groups   int           `json:"groups"`
	Duration time.Duration `json:"duration_ns"`
}

func (r ReplayResult) BytesPerSecond() float64 {
	if r.Duration <= 0 {
		return 0
	}
	return float64(r.Bytes) / r.Duration.Seconds()
}

func ReplayBaseline(ctx context.Context, dir string, report *model.Report, out io.Writer) (ReplayResult, error) {
	var result ReplayResult
	started := time.Now()
	files := make(map[uint64]*os.File, len(report.Segments))
	defer func() {
		for _, file := range files {
			file.Close()
		}
	}()
	for _, seg := range report.Segments {
		for _, group := range seg.Groups {
			if err := ctx.Err(); err != nil {
				return result, err
			}
			file := files[group.SegmentID]
			if file == nil {
				var err error
				file, err = os.Open(filepath.Join(dir, seg.File))
				if err != nil {
					return result, err
				}
				files[group.SegmentID] = file
			}
			n, err := io.CopyN(out, io.NewSectionReader(file, group.PayloadOffset, group.PayloadLength), group.PayloadLength)
			if err != nil {
				return result, fmt.Errorf("replay group %d: %w", group.GroupID, err)
			}
			result.Bytes += n
			result.Groups++
		}
	}
	result.Duration = time.Since(started)
	return result, nil
}

func ReplayMapped(ctx context.Context, dir string, report *model.Report, out io.Writer) (ReplayResult, error) {
	var (
		baseID uint64
		lookup []*model.Group
	)
	if report.Summary.GroupCount > 0 {
		minID, maxID := ^uint64(0), uint64(0)
		for _, seg := range report.Segments {
			for _, group := range seg.Groups {
				if group.GroupID < minID {
					minID = group.GroupID
				}
				if group.GroupID > maxID {
					maxID = group.GroupID
				}
			}
		}
		span := maxID - minID + 1
		if span <= uint64(report.Summary.GroupCount)*4+1024 {
			baseID = minID
			lookup = make([]*model.Group, span)
		}
	}
	var fallback map[uint64]*model.Group
	if lookup == nil {
		fallback = make(map[uint64]*model.Group, report.Summary.GroupCount)
	}
	for i := range report.Segments {
		for j := range report.Segments[i].Groups {
			group := &report.Segments[i].Groups[j]
			if lookup != nil {
				lookup[group.GroupID-baseID] = group
			} else {
				fallback[group.GroupID] = group
			}
		}
	}
	var result ReplayResult
	started := time.Now()
	files := make(map[uint64]*os.File, len(report.Segments))
	defer func() {
		for _, file := range files {
			file.Close()
		}
	}()
	for si := range report.Segments {
		seg := &report.Segments[si]
		for gi := range seg.Groups {
			group := &seg.Groups[gi]
			if err := ctx.Err(); err != nil {
				return result, err
			}
			var mapped *model.Group
			var ok bool
			if lookup != nil {
				mapped = lookup[group.GroupID-baseID]
				ok = mapped != nil
			} else {
				mapped, ok = fallback[group.GroupID]
			}
			if !ok || mapped.Status != model.StatusHealthy {
				continue
			}
			file := files[group.SegmentID]
			if file == nil {
				var err error
				file, err = os.Open(filepath.Join(dir, seg.File))
				if err != nil {
					return result, err
				}
				files[group.SegmentID] = file
			}
			n, err := io.CopyN(out, io.NewSectionReader(file, mapped.PayloadOffset, mapped.PayloadLength), mapped.PayloadLength)
			if err != nil {
				return result, fmt.Errorf("replay group %d: %w", group.GroupID, err)
			}
			result.Bytes += n
			result.Groups++
		}
	}
	result.Duration = time.Since(started)
	return result, nil
}

func ThroughputRetention(baseline, mapped ReplayResult) float64 {
	base := baseline.BytesPerSecond()
	if base == 0 {
		return 1
	}
	return mapped.BytesPerSecond() / base
}
