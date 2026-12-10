package orphan

import (
	"context"
	"time"
)

// Class is the startup orphan-mode classification for one filesystem entry.
type Class string

const (
	ClassActive           Class = "active"
	ClassFailedUpload     Class = "failed_upload"
	ClassHistoryRetained  Class = "history_retained"
	ClassHistoryExpired   Class = "history_expired"
	ClassUploadInProgress Class = "upload_in_progress"
	ClassUnknownHold      Class = "unknown_hold"
	ClassInternal         Class = "internal_state"
)

// Classification is the conservative decision made for one path.
type Classification struct {
	Path      string    `json:"path"`
	Class     Class     `json:"class"`
	Eligible  bool      `json:"eligible_for_reclaim"`
	Reason    string    `json:"reason"`
	SizeBytes int64     `json:"size_bytes"`
	ModTime   time.Time `json:"mod_time"`
	Inode     uint64    `json:"inode,omitempty"`
}

// Config controls scanning, safety margins, resource budgets and SLO gates.
type Config struct {
	Root string
	Now  time.Time

	ScanWorkers    int
	ReclaimWorkers int
	JobQueueDepth  int
	SamplePerClass int
	StateDirName   string

	StartupTimeout time.Duration
	ReclaimTimeout time.Duration
	Threshold      float64
	IOTolerance    float64
	RSSLimitBytes  int64

	StaleUploadAfter    time.Duration
	RecentArtifactGrace time.Duration
}

// DefaultConfig returns production-oriented defaults. All defaults are bounded.
func DefaultConfig(root string) Config {
	return Config{
		Root:                root,
		ScanWorkers:         8,
		ReclaimWorkers:      8,
		JobQueueDepth:       64,
		SamplePerClass:      32,
		StateDirName:        ".orphan-state",
		StartupTimeout:      20 * time.Second,
		ReclaimTimeout:      5 * time.Minute,
		Threshold:           0.90,
		IOTolerance:         0.10,
		RSSLimitBytes:       256 << 20,
		StaleUploadAfter:    5 * time.Minute,
		RecentArtifactGrace: 30 * time.Second,
	}
}

func (c *Config) normalize() error {
	if c.Root == "" {
		return ErrEmptyRoot
	}
	if c.Now.IsZero() {
		c.Now = time.Now()
	}
	if c.ScanWorkers <= 0 {
		c.ScanWorkers = 8
	}
	if c.ReclaimWorkers <= 0 {
		c.ReclaimWorkers = 8
	}
	if c.JobQueueDepth <= 0 {
		c.JobQueueDepth = c.ScanWorkers * 8
	}
	if c.SamplePerClass < 0 {
		c.SamplePerClass = 0
	}
	if c.StateDirName == "" {
		c.StateDirName = ".orphan-state"
	}
	if c.StartupTimeout <= 0 {
		c.StartupTimeout = 20 * time.Second
	}
	if c.ReclaimTimeout <= 0 {
		c.ReclaimTimeout = 5 * time.Minute
	}
	if c.Threshold <= 0 || c.Threshold > 1 {
		c.Threshold = 0.90
	}
	if c.IOTolerance < 0 {
		c.IOTolerance = 0.10
	}
	if c.RSSLimitBytes <= 0 {
		c.RSSLimitBytes = 256 << 20
	}
	if c.StaleUploadAfter <= 0 {
		c.StaleUploadAfter = 5 * time.Minute
	}
	if c.RecentArtifactGrace <= 0 {
		c.RecentArtifactGrace = 30 * time.Second
	}
	return nil
}

// ScanReport is the bounded summary returned after a streaming startup scan.
type ScanReport struct {
	Root               string             `json:"root"`
	ScanID             string             `json:"scan_id"`
	StartedAt          time.Time          `json:"started_at"`
	Duration           time.Duration      `json:"duration"`
	DurationMS         int64              `json:"duration_ms"`
	PlanPath           string             `json:"plan_path"`
	CurrentManifest    string             `json:"current_manifest"`
	EntriesScanned     int64              `json:"entries_scanned"`
	FilesScanned       int64              `json:"files_scanned"`
	DirectoriesScanned int64              `json:"directories_scanned"`
	GoneDuringScan     int64              `json:"gone_during_scan"`
	FilesByClass       map[Class]int64    `json:"files_by_class"`
	BytesByClass       map[Class]int64    `json:"bytes_by_class"`
	EligibleFiles      int64              `json:"eligible_files"`
	EligibleBytes      int64              `json:"eligible_bytes"`
	ProtectedFiles     int64              `json:"protected_files"`
	ProtectedBytes     int64              `json:"protected_bytes"`
	Samples            map[Class][]string `json:"samples"`
	IO                 IOMetrics          `json:"io"`
	Warnings           []string           `json:"warnings,omitempty"`
}

// ReclaimReport records what the bounded plan executor removed.
type ReclaimReport struct {
	PlanPath           string        `json:"plan_path"`
	StartedAt          time.Time     `json:"started_at"`
	FinishedAt         time.Time     `json:"finished_at"`
	Duration           time.Duration `json:"duration"`
	DurationMS         int64         `json:"duration_ms"`
	PlannedFiles       int64         `json:"planned_files"`
	DeletedFiles       int64         `json:"deleted_files"`
	AlreadyAbsentFiles int64         `json:"already_absent_files"`
	FailedFiles        int64         `json:"failed_files"`
	RefusedProtected   int64         `json:"refused_protected_files"`
	InvalidPlanEntries int64         `json:"invalid_plan_entries"`
	PlannedBytes       int64         `json:"planned_bytes"`
	ReleasedBytes      int64         `json:"released_bytes"`
	AlreadyAbsentBytes int64         `json:"already_absent_bytes"`
	FailedBytes        int64         `json:"failed_bytes"`
	ReleaseRatio       float64       `json:"release_ratio"`
	Threshold          float64       `json:"threshold"`
	ThresholdReached   bool          `json:"threshold_reached"`
	TimeToThreshold    time.Duration `json:"time_to_threshold"`
	TimeToThresholdMS  int64         `json:"time_to_threshold_ms"`
}

// Startup is the orchestration handle for an orphan-mode LSM startup.
type Startup struct {
	Config    Config
	Scanner   *Scanner
	Report    *ScanReport
	Reclaimer *Reclaimer
	lock      *FileLock
}

// Reclaim runs the deletion plan with the configured five-minute budget.
func (s *Startup) Reclaim(ctx context.Context) (*ReclaimReport, error) {
	ctx, cancel := context.WithTimeout(ctx, s.Config.ReclaimTimeout)
	defer cancel()
	return s.Reclaimer.Run(ctx)
}
