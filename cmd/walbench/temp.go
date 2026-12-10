package main

import "os"

func mkTempDir() (string, error) {
	return os.MkdirTemp("", "walcap-bench-*")
}

func removeTempDir(path string) {
	_ = os.RemoveAll(path)
}
