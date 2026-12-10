package orphan

import "errors"

var (
	// ErrEmptyRoot is returned when no LSM data directory is configured.
	ErrEmptyRoot = errors.New("orphan: root directory is empty")
	// ErrCurrentMissing means the authoritative CURRENT pointer is absent.
	ErrCurrentMissing = errors.New("orphan: CURRENT manifest pointer is missing")
	// ErrManifestInvalid means CURRENT or the current manifest cannot be trusted.
	ErrManifestInvalid = errors.New("orphan: current manifest is invalid")
	// ErrPathOutsideRoot prevents any classification or deletion from escaping Root.
	ErrPathOutsideRoot = errors.New("orphan: path escapes data root")
	// ErrPlanInvalid means a reclaim plan entry fails the second safety check.
	ErrPlanInvalid = errors.New("orphan: invalid reclaim plan entry")
	// ErrRSSBudgetExceeded is a hard resource guard used by acceptance runs.
	ErrRSSBudgetExceeded = errors.New("orphan: RSS budget exceeded")
	// ErrLockBusy means another startup process owns the LSM LOCK.
	ErrLockBusy = errors.New("orphan: LSM LOCK is already held")
)
