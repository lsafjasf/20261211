//go:build !linux

package timing

import "time"

func systemMono(fallbackStart time.Time) time.Duration {
	return time.Since(fallbackStart)
}
