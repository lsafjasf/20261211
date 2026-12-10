package orphan

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type manifestFile struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}

type manifestData struct {
	FormatVersion int            `json:"format_version"`
	ActiveFiles   []manifestFile `json:"active_files"`
	Files         []manifestFile `json:"files"`
	WALFiles      []string       `json:"wal_files"`
	Metadata      []string       `json:"metadata"`
}

type retentionFile struct {
	Path        string    `json:"path"`
	RetainUntil time.Time `json:"retain_until"`
	Reason      string    `json:"reason"`
}

type retentionIndex struct {
	Files []retentionFile `json:"files"`
}

type uploadRecord struct {
	Path      string    `json:"path"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	Bytes     int64     `json:"bytes"`
	Error     string    `json:"error"`
}

type uploadJournal struct {
	Uploads map[string]uploadRecord `json:"uploads"`
}

// References is the immutable safety authority for one startup scan.
type References struct {
	Root            string
	CurrentPath     string
	ManifestPath    string
	Active          map[string]struct{}
	Retention       map[string]retentionFile
	Uploads         map[string]uploadRecord
	ManifestEntries []manifestFile
}

func (r *References) IsActive(rel string) bool {
	_, ok := r.Active[rel]
	return ok
}

// ProtectedPaths returns paths that a reclaim plan must never remove.
func (r *References) ProtectedPaths(now time.Time) map[string]struct{} {
	protected := make(map[string]struct{}, len(r.Active)+len(r.Retention)+len(r.Uploads))
	for path := range r.Active {
		protected[path] = struct{}{}
	}
	for path, record := range r.Retention {
		if record.RetainUntil.After(now) || record.RetainUntil.Equal(now) {
			protected[path] = struct{}{}
		}
	}
	for path, record := range r.Uploads {
		status := strings.ToLower(strings.TrimSpace(record.Status))
		if status == "uploading" || status == "in_progress" || status == "pending" || status == "started" {
			protected[path] = struct{}{}
		}
	}
	return protected
}

func readJSONFile(path string, counter func(int)) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if counter != nil {
		counter(len(data))
	}
	return data, nil
}

// LoadReferences reads CURRENT and the current manifest plus optional policy
// journals. Missing optional policy files are normal for a minimal LSM root.
func LoadReferences(cfg Config, io *IOCollector) (*References, error) {
	if err := cfg.normalize(); err != nil {
		return nil, err
	}
	if io == nil {
		io = &IOCollector{}
	}

	currentBytes, err := readJSONFile(filepath.Join(cfg.Root, "CURRENT"), io.addManifestRead)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrCurrentMissing
		}
		return nil, err
	}
	currentName := strings.TrimSpace(strings.Split(string(currentBytes), "\n")[0])
	currentName = strings.TrimSpace(currentName)
	if currentName == "" || strings.ContainsAny(currentName, `/\`) || !strings.HasPrefix(currentName, "MANIFEST-") {
		return nil, ErrManifestInvalid
	}

	manifestPath := filepath.Join(cfg.Root, currentName)
	manifestBytes, err := readJSONFile(manifestPath, io.addManifestRead)
	if err != nil {
		return nil, fmtError(ErrManifestInvalid, err)
	}
	var manifest manifestData
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		return nil, fmtError(ErrManifestInvalid, err)
	}

	refs := &References{
		Root:         cfg.Root,
		CurrentPath:  "CURRENT",
		ManifestPath: filepath.ToSlash(currentName),
		Active:       make(map[string]struct{}),
		Retention:    make(map[string]retentionFile),
		Uploads:      make(map[string]uploadRecord),
	}

	addActive := func(candidate string) error {
		rel, err := NormalizeRel(cfg.Root, candidate)
		if err != nil {
			return err
		}
		refs.Active[rel] = struct{}{}
		return nil
	}

	for _, required := range []string{"CURRENT", currentName, "LOCK"} {
		if err := addActive(required); err != nil {
			return nil, err
		}
	}

	files := append([]manifestFile(nil), manifest.ActiveFiles...)
	files = append(files, manifest.Files...)
	refs.ManifestEntries = files
	for _, file := range files {
		if err := addActive(file.Path); err != nil {
			return nil, err
		}
	}
	for _, wal := range manifest.WALFiles {
		if err := addActive(wal); err != nil {
			return nil, err
		}
	}
	for _, metadata := range manifest.Metadata {
		if err := addActive(metadata); err != nil {
			return nil, err
		}
	}

	if err := loadRetentionIndexes(cfg.Root, refs, io); err != nil {
		return nil, err
	}
	if err := loadUploadJournals(cfg.Root, refs, io); err != nil {
		return nil, err
	}
	return refs, nil
}

func loadRetentionIndexes(root string, refs *References, io *IOCollector) error {
	paths := []string{"retention.json", filepath.Join("history", "retention.json")}
	for _, relPath := range paths {
		full := filepath.Join(root, filepath.FromSlash(relPath))
		data, err := readJSONFile(full, io.addJournalRead)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return err
		}
		var index retentionIndex
		if err := json.Unmarshal(data, &index); err != nil {
			return fmtError(ErrManifestInvalid, err)
		}
		for _, record := range index.Files {
			rel, err := NormalizeRel(root, record.Path)
			if err != nil {
				return err
			}
			refs.Retention[rel] = record
		}
	}
	return nil
}

func loadUploadJournals(root string, refs *References, io *IOCollector) error {
	paths := []string{
		"upload-journal.json",
		filepath.Join("upload-staging", "upload-journal.json"),
		filepath.Join("uploads", "journal.json"),
	}
	for _, relPath := range paths {
		full := filepath.Join(root, filepath.FromSlash(relPath))
		data, err := readJSONFile(full, io.addJournalRead)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return err
		}
		var journal uploadJournal
		if err := json.Unmarshal(data, &journal); err != nil {
			return fmtError(ErrManifestInvalid, err)
		}
		for _, record := range journal.Uploads {
			rel, err := NormalizeRel(root, record.Path)
			if err != nil {
				return err
			}
			refs.Uploads[rel] = record
		}
	}
	return nil
}

func fmtError(base error, cause error) error {
	return &joinError{base: base, cause: cause}
}

type joinError struct {
	base  error
	cause error
}

func (e *joinError) Error() string { return e.base.Error() + ": " + e.cause.Error() }
func (e *joinError) Unwrap() error { return e.cause }
