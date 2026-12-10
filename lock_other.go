//go:build !linux

package orphan

import "os"

func lockFile(*os.File) error   { return nil }
func unlockFile(*os.File) error { return nil }
