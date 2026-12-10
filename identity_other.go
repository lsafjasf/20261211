//go:build !linux

package orphan

import "os"

func identityFromInfo(os.FileInfo) (uint64, bool) {
	return 0, false
}
