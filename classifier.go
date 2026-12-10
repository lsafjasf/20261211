package orphan

import (
	"os"
	"path"
	"regexp"
	"strings"
)

var manifestPattern = regexp.MustCompile(`^MANIFEST-[0-9]+$`)
var optionPattern = regexp.MustCompile(`^OPTIONS-[0-9]+$`)

// Classifier makes the safety decision for one normalized relative path.
type Classifier struct {
	cfg  Config
	refs *References
}

func NewClassifier(cfg Config, refs *References) *Classifier {
	return &Classifier{cfg: cfg, refs: refs}
}

// Classify is pure with respect to the filesystem except for the supplied
// FileInfo. The caller supplies Lstat information so symlinks are not followed.
func (c *Classifier) Classify(rel string, info os.FileInfo) Classification {
	rel = path.Clean(filepathToSlash(rel))
	base := path.Base(rel)
	result := Classification{Path: rel, SizeBytes: 0, ModTime: c.cfg.Now}
	if info != nil {
		result.SizeBytes = info.Size()
		result.ModTime = info.ModTime()
		if stat, ok := identityFromInfo(info); ok {
			result.Inode = stat
		}
	}

	if rel == c.cfg.StateDirName || strings.HasPrefix(rel, c.cfg.StateDirName+"/") {
		result.Class = ClassInternal
		result.Reason = "orphan-state-directory"
		return result
	}

	if c.refs.IsActive(rel) {
		result.Class = ClassActive
		result.Reason = "referenced-by-current-manifest"
		return result
	}

	if isProtectedLSMName(rel) {
		result.Class = ClassActive
		result.Reason = "lsm-runtime-metadata-name"
		return result
	}

	if record, ok := c.refs.Retention[rel]; ok {
		if record.RetainUntil.After(c.cfg.Now) || record.RetainUntil.Equal(c.cfg.Now) {
			result.Class = ClassHistoryRetained
			result.Reason = "retention-window-active"
			return result
		}
		result.Class = ClassHistoryExpired
		result.Eligible = true
		result.Reason = "retention-window-expired"
		return result
	}

	if record, ok := c.refs.Uploads[rel]; ok {
		return c.classifyUploadRecord(rel, record, result)
	}

	if isUploadArtifact(rel, base) {
		if info != nil && c.cfg.Now.Sub(info.ModTime()) < c.cfg.RecentArtifactGrace {
			result.Class = ClassUploadInProgress
			result.Reason = "recent-temp-artifact-without-terminal-journal"
			return result
		}
		result.Class = ClassFailedUpload
		result.Eligible = true
		result.Reason = "interrupted-upload-temp-artifact"
		return result
	}

	if isHistoryArea(rel) {
		result.Class = ClassUnknownHold
		result.Reason = "history-path-without-retention-registration"
		return result
	}

	if info != nil && info.Mode()&os.ModeSymlink != 0 {
		result.Class = ClassUnknownHold
		result.Reason = "symlink-not-followed"
		return result
	}

	if isLSMDataName(base) {
		result.Class = ClassUnknownHold
		result.Reason = "unreferenced-lsm-data-needs-manifest-review"
		return result
	}

	result.Class = ClassUnknownHold
	result.Reason = "no-safe-reclaim-evidence"
	return result
}

func (c *Classifier) classifyUploadRecord(rel string, record uploadRecord, result Classification) Classification {
	status := strings.ToLower(strings.TrimSpace(record.Status))
	updated := record.UpdatedAt
	if updated.IsZero() {
		updated = record.CreatedAt
	}
	if updated.IsZero() && result.ModTime.UnixNano() > 0 {
		updated = result.ModTime
	}

	switch status {
	case "failed", "error", "aborted", "canceled", "cancelled":
		result.Class = ClassFailedUpload
		result.Eligible = true
		result.Reason = "upload-journal-terminal-" + status
		return result
	case "completed", "committed", "succeeded", "success":
		result.Class = ClassUnknownHold
		result.Reason = "upload-journal-completed-needs-commit-review"
		return result
	case "uploading", "in_progress", "pending", "started", "":
		if !updated.IsZero() && c.cfg.Now.Sub(updated) > c.cfg.StaleUploadAfter {
			result.Class = ClassFailedUpload
			result.Eligible = true
			result.Reason = "stale-upload-heartbeat"
			return result
		}
		result.Class = ClassUploadInProgress
		result.Reason = "upload-journal-active"
		return result
	default:
		result.Class = ClassUnknownHold
		result.Reason = "unknown-upload-status:" + status
		return result
	}
}

func isProtectedLSMName(rel string) bool {
	if rel == "CURRENT" || rel == "LOCK" {
		return true
	}
	dir, base := path.Split(rel)
	if dir != "" && dir != "/" {
		return false
	}
	return manifestPattern.MatchString(base) || optionPattern.MatchString(base)
}

func isUploadArtifact(rel, base string) bool {
	dir := path.Dir(rel)
	inUploadArea := dir == "upload-staging" || dir == "uploads" ||
		strings.HasPrefix(dir, "upload-staging/") || strings.HasPrefix(dir, "uploads/")
	if inUploadArea && (strings.HasSuffix(base, ".part") ||
		strings.HasSuffix(base, ".partial") || strings.HasSuffix(base, ".tmp") ||
		strings.HasSuffix(base, ".temp") || strings.HasSuffix(base, ".uploading") ||
		strings.HasSuffix(base, ".stage")) {
		return true
	}
	return strings.HasSuffix(base, ".part") ||
		strings.HasSuffix(base, ".partial") ||
		strings.HasSuffix(base, ".uploading") ||
		strings.HasSuffix(base, ".stage")
}

func isHistoryArea(rel string) bool {
	first := strings.SplitN(rel, "/", 2)[0]
	switch first {
	case "history", "historical", "archive", "retention":
		return true
	default:
		return false
	}
}

func isLSMDataName(base string) bool {
	switch {
	case strings.HasSuffix(base, ".sst"), strings.HasSuffix(base, ".ldb"):
		return true
	case strings.HasSuffix(base, ".log"), strings.HasSuffix(base, ".wal"):
		return true
	default:
		return false
	}
}

func filepathToSlash(p string) string {
	return strings.ReplaceAll(p, string(os.PathSeparator), "/")
}
