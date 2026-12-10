package orphan

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func testConfig(root string, now time.Time) Config {
	cfg := DefaultConfig(root)
	cfg.Now = now
	cfg.ScanWorkers = 2
	cfg.ReclaimWorkers = 2
	return cfg
}

func writeTestFile(t *testing.T, path string, content []byte, modTime time.Time) os.FileInfo {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
	if !modTime.IsZero() {
		if err := os.Chtimes(path, modTime, modTime); err != nil {
			t.Fatal(err)
		}
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info
}

func TestNormalizeRelContainment(t *testing.T) {
	root := t.TempDir()
	cases := []struct {
		name      string
		candidate string
		want      string
		wantErr   bool
	}{
		{name: "relative", candidate: "data/000001.sst", want: "data/000001.sst"},
		{name: "absolute inside", candidate: filepath.Join(root, "data", "000001.sst"), want: "data/000001.sst"},
		{name: "parent escape", candidate: "../outside.sst", wantErr: true},
		{name: "absolute outside", candidate: filepath.Join(t.TempDir(), "secret.sst"), wantErr: true},
		{name: "empty", candidate: " ", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NormalizeRel(root, tc.candidate)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for %q, got %q", tc.candidate, got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("NormalizeRel() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestClassifierSafetyPrecedenceAndBoundaries(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	root := t.TempDir()
	cfg := testConfig(root, now)
	refs := &References{
		Root:   root,
		Active: map[string]struct{}{"upload-staging/active-part.part": {}},
		Retention: map[string]retentionFile{
			"history/protected.sst": {Path: "history/protected.sst", RetainUntil: now},
			"history/future.sst":    {Path: "history/future.sst", RetainUntil: now.Add(time.Hour)},
			"history/expired.sst":   {Path: "history/expired.sst", RetainUntil: now.Add(-time.Minute)},
		},
		Uploads: map[string]uploadRecord{
			"upload-staging/failed.part": {Path: "upload-staging/failed.part", Status: "failed", UpdatedAt: now.Add(-time.Hour)},
			"upload-staging/active.part": {Path: "upload-staging/active.part", Status: "uploading", UpdatedAt: now},
			"upload-staging/stale.part":  {Path: "upload-staging/stale.part", Status: "uploading", UpdatedAt: now.Add(-10 * time.Minute)},
			"upload-staging/live.part":   {Path: "upload-staging/live.part", Status: "uploading", UpdatedAt: now.Add(-time.Second)},
		},
	}
	classifier := NewClassifier(cfg, refs)

	activePart := writeTestFile(t, filepath.Join(root, "upload-staging/active-part.part"), []byte("active"), now)
	got := classifier.Classify("upload-staging/active-part.part", activePart)
	if got.Class != ClassActive || got.Eligible {
		t.Fatalf("manifest/active reference must win, got %+v", got)
	}

	boundary := writeTestFile(t, filepath.Join(root, "history/protected.sst"), []byte("h"), now)
	got = classifier.Classify("history/protected.sst", boundary)
	if got.Class != ClassHistoryRetained || got.Eligible {
		t.Fatalf("retention boundary inclusive should protect, got %+v", got)
	}

	expired := writeTestFile(t, filepath.Join(root, "history/expired.sst"), []byte("h"), now.Add(-2*time.Hour))
	got = classifier.Classify("history/expired.sst", expired)
	if got.Class != ClassHistoryExpired || !got.Eligible {
		t.Fatalf("expired history should be eligible, got %+v", got)
	}

	stale := writeTestFile(t, filepath.Join(root, "upload-staging/stale.part"), []byte("p"), now.Add(-10*time.Minute))
	got = classifier.Classify("upload-staging/stale.part", stale)
	if got.Class != ClassFailedUpload || !got.Eligible || got.Reason != "stale-upload-heartbeat" {
		t.Fatalf("stale upload should become failed, got %+v", got)
	}

	live := writeTestFile(t, filepath.Join(root, "upload-staging/live.part"), []byte("p"), now)
	got = classifier.Classify("upload-staging/live.part", live)
	if got.Class != ClassUploadInProgress || got.Eligible {
		t.Fatalf("fresh upload must remain protected, got %+v", got)
	}

	recentTemp := writeTestFile(t, filepath.Join(root, "upload-staging/recent.tmp"), []byte("t"), now.Add(-time.Second))
	got = classifier.Classify("upload-staging/recent.tmp", recentTemp)
	if got.Class != ClassUploadInProgress || got.Eligible {
		t.Fatalf("recent unjournaled temp should use grace hold, got %+v", got)
	}

	oldTemp := writeTestFile(t, filepath.Join(root, "upload-staging/old.stage"), []byte("t"), now.Add(-time.Hour))
	got = classifier.Classify("upload-staging/old.stage", oldTemp)
	if got.Class != ClassFailedUpload || !got.Eligible {
		t.Fatalf("aged unjournaled temp should be failed upload, got %+v", got)
	}

	unreferenced := writeTestFile(t, filepath.Join(root, "orphan-9.sst"), []byte("sst"), now.Add(-24*time.Hour))
	got = classifier.Classify("orphan-9.sst", unreferenced)
	if got.Class != ClassUnknownHold || got.Eligible {
		t.Fatalf("unreferenced SST must be held for review, got %+v", got)
	}
}
