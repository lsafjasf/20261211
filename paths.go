package orphan

import (
	"path/filepath"
	"strings"
)

// NormalizeRel converts a manifest/journal path to a slash-separated path
// relative to Root. Absolute paths are accepted only when they stay in Root.
func NormalizeRel(root, candidate string) (string, error) {
	candidate = strings.TrimSpace(candidate)
	if candidate == "" {
		return "", ErrManifestInvalid
	}

	var rel string
	if filepath.IsAbs(candidate) {
		relative, err := filepath.Rel(filepath.Clean(root), filepath.Clean(candidate))
		if err != nil {
			return "", err
		}
		rel = relative
	} else {
		rel = filepath.Clean(candidate)
	}

	rel = filepath.ToSlash(rel)
	if rel == "." || rel == ".." || strings.HasPrefix(rel, "../") || filepath.IsAbs(rel) {
		return "", ErrPathOutsideRoot
	}
	return rel, nil
}

// JoinRoot joins a normalized relative path to Root and verifies containment.
func JoinRoot(root, rel string) (string, error) {
	normalized, err := NormalizeRel(root, rel)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, filepath.FromSlash(normalized)), nil
}

func isWithinRoot(root, target string) bool {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(target))
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func baseName(rel string) string {
	return filepath.Base(filepath.FromSlash(rel))
}
