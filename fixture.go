package orphan

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// FixtureSpec defines a deterministic LSM directory with all orphan classes.
type FixtureSpec struct {
	Now                  time.Time
	ActiveFiles          int
	ActiveFileBytes      int64
	WALBytes             int64
	FailedUploadFiles    int
	FailedFileBytes      int64
	HistoryRetainedFiles int
	HistoryExpiredFiles  int
	HistoryFileBytes     int64
	UnknownHoldFiles     int
	RecentUploadFiles    int
}

// DefaultFixtureSpec is fast enough for unit tests while retaining all classes.
func DefaultFixtureSpec() FixtureSpec {
	now := time.Now()
	return FixtureSpec{
		Now:                  now,
		ActiveFiles:          96,
		ActiveFileBytes:      256 << 10,
		WALBytes:             1 << 20,
		FailedUploadFiles:    240,
		FailedFileBytes:      1 << 20,
		HistoryRetainedFiles: 48,
		HistoryExpiredFiles:  120,
		HistoryFileBytes:     1 << 20,
		UnknownHoldFiles:     24,
		RecentUploadFiles:    2,
	}
}

// FixtureReport summarizes the generated scenario and expected reclaim set.
type FixtureReport struct {
	Root               string      `json:"root"`
	Spec               FixtureSpec `json:"spec"`
	ReclaimableFiles   int         `json:"reclaimable_files"`
	ReclaimableBytes   int64       `json:"reclaimable_bytes"`
	ProtectedDataBytes int64       `json:"protected_data_bytes"`
	CurrentManifest    string      `json:"current_manifest"`
	UploadJournal      string      `json:"upload_journal"`
	RetentionIndex     string      `json:"retention_index"`
}

// BuildFixture creates a realistic tree containing active LSM files, terminal
// and interrupted upload artifacts, retained/expired history, unknown holds,
// a recent temp file and a symlink. Sparse tails keep large byte scenarios fast.
func BuildFixture(root string, spec FixtureSpec) (*FixtureReport, error) {
	if spec.Now.IsZero() {
		spec.Now = time.Now()
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}

	report := &FixtureReport{Root: root, Spec: spec, CurrentManifest: "MANIFEST-000001"}
	active := make([]manifestFile, 0, spec.ActiveFiles+1)
	for i := 0; i < spec.ActiveFiles; i++ {
		rel := fmt.Sprintf("data/%06d.sst", i)
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := createSparseFixtureFile(full, spec.ActiveFileBytes, []byte(fmt.Sprintf("ACTIVE-SST-%06d\n", i))); err != nil {
			return nil, err
		}
		active = append(active, manifestFile{Path: rel, Size: spec.ActiveFileBytes})
		report.ProtectedDataBytes += spec.ActiveFileBytes
	}

	walRel := "WAL-000001.log"
	if spec.WALBytes > 0 {
		if err := createSparseFixtureFile(filepath.Join(root, walRel), spec.WALBytes, []byte("ACTIVE-WAL\n")); err != nil {
			return nil, err
		}
		report.ProtectedDataBytes += spec.WALBytes
	}
	if err := os.WriteFile(filepath.Join(root, "LOCK"), nil, 0o644); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(root, "CURRENT"), []byte("MANIFEST-000001\n"), 0o644); err != nil {
		return nil, err
	}

	manifest := manifestData{
		FormatVersion: 1,
		ActiveFiles:   active,
		WALFiles:      []string{walRel},
	}
	if err := writeJSONFile(filepath.Join(root, "MANIFEST-000001"), manifest); err != nil {
		return nil, err
	}
	if err := writeJSONFile(filepath.Join(root, "MANIFEST-000000"), manifestData{FormatVersion: 0}); err != nil {
		return nil, err
	}

	journal := uploadJournal{Uploads: make(map[string]uploadRecord, spec.FailedUploadFiles)}
	oldTime := spec.Now.Add(-2 * time.Hour)
	for i := 0; i < spec.FailedUploadFiles; i++ {
		var rel string
		if i%5 == 0 {
			rel = fmt.Sprintf("upload-staging/%06d.stage", i)
			full := filepath.Join(root, filepath.FromSlash(rel))
			if err := createSparseFixtureFile(full, spec.FailedFileBytes, []byte("STAGE\n")); err != nil {
				return nil, err
			}
			if err := os.Chtimes(full, oldTime, oldTime); err != nil {
				return nil, err
			}
		} else {
			rel = fmt.Sprintf("upload-staging/up-%06d.part", i)
			full := filepath.Join(root, filepath.FromSlash(rel))
			if err := createSparseFixtureFile(full, spec.FailedFileBytes, []byte("UPLOAD-PART\n")); err != nil {
				return nil, err
			}
			id := fmt.Sprintf("upload-%06d", i)
			journal.Uploads[id] = uploadRecord{
				Path:      rel,
				Status:    "failed",
				CreatedAt: spec.Now.Add(-3 * time.Hour),
				UpdatedAt: oldTime,
				Bytes:     spec.FailedFileBytes,
				Error:     "multipart upload interrupted",
			}
		}
		report.ReclaimableFiles++
		report.ReclaimableBytes += spec.FailedFileBytes
	}
	report.UploadJournal = filepath.Join("upload-staging", "upload-journal.json")
	if err := writeJSONFile(filepath.Join(root, "upload-staging", "upload-journal.json"), journal); err != nil {
		return nil, err
	}

	for i := 0; i < spec.RecentUploadFiles; i++ {
		rel := fmt.Sprintf("upload-staging/recent-%06d.part", i)
		if err := createSparseFixtureFile(filepath.Join(root, filepath.FromSlash(rel)), spec.FailedFileBytes, []byte("RECENT\n")); err != nil {
			return nil, err
		}
		report.ProtectedDataBytes += spec.FailedFileBytes
	}

	retention := retentionIndex{Files: make([]retentionFile, 0, spec.HistoryRetainedFiles+spec.HistoryExpiredFiles)}
	for i := 0; i < spec.HistoryRetainedFiles; i++ {
		rel := fmt.Sprintf("history/retained/%06d.sst", i)
		if err := createSparseFixtureFile(filepath.Join(root, filepath.FromSlash(rel)), spec.HistoryFileBytes, []byte("HISTORY-RETAINED\n")); err != nil {
			return nil, err
		}
		retention.Files = append(retention.Files, retentionFile{Path: rel, RetainUntil: spec.Now.Add(24 * time.Hour), Reason: "compliance-retention"})
		report.ProtectedDataBytes += spec.HistoryFileBytes
	}
	for i := 0; i < spec.HistoryExpiredFiles; i++ {
		rel := fmt.Sprintf("history/expired/%06d.sst", i)
		if err := createSparseFixtureFile(filepath.Join(root, filepath.FromSlash(rel)), spec.HistoryFileBytes, []byte("HISTORY-EXPIRED\n")); err != nil {
			return nil, err
		}
		retention.Files = append(retention.Files, retentionFile{Path: rel, RetainUntil: spec.Now.Add(-time.Hour), Reason: "retention-expired"})
		report.ReclaimableFiles++
		report.ReclaimableBytes += spec.HistoryFileBytes
	}
	report.RetentionIndex = filepath.Join("history", "retention.json")
	if err := writeJSONFile(filepath.Join(root, "history", "retention.json"), retention); err != nil {
		return nil, err
	}

	for i := 0; i < spec.UnknownHoldFiles; i++ {
		rel := fmt.Sprintf("orphan-table-%06d.sst", i)
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := createSparseFixtureFile(full, 256<<10, []byte("UNKNOWN-ORPHAN\n")); err != nil {
			return nil, err
		}
		if err := os.Chtimes(full, oldTime, oldTime); err != nil {
			return nil, err
		}
		report.ProtectedDataBytes += 256 << 10
	}

	symlinkPath := filepath.Join(root, "active-link.sst")
	_ = os.Remove(symlinkPath)
	if err := os.Symlink(filepath.Join(root, "data", "000000.sst"), symlinkPath); err != nil {
		return nil, err
	}
	report.ProtectedDataBytes += spec.ActiveFileBytes
	return report, nil
}

func createSparseFixtureFile(path string, size int64, marker []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if len(marker) > 0 {
		if _, err := file.Write(marker); err != nil {
			_ = file.Close()
			return err
		}
	}
	if err := file.Truncate(size); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

func writeJSONFile(path string, value any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}
