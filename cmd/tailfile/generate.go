package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"tailfile/internal/tailfile"
)

func runGenerate(args []string) error {
	fs := flag.NewFlagSet("generate", flag.ContinueOnError)
	path := fs.String("path", "", "output file")
	records := fs.Int("records", 1024, "record count")
	payloadSize := fs.Int("payload", 4096, "payload bytes per record")
	seed := fs.Uint64("seed", 1, "deterministic payload seed")
	syncEach := fs.Bool("sync", false, "fsync after every append")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *path == "" || *records < 0 || *payloadSize < 0 {
		return fmt.Errorf("--path is required, --records and --payload must be non-negative")
	}
	writer, err := tailfile.Create(*path, tailfile.Options{SyncEveryWrite: *syncEach})
	if err != nil {
		return err
	}
	state := *seed
	payload := make([]byte, *payloadSize)
	for i := 0; i < *records; i++ {
		state = state*6364136223846793005 + 1442695040888963407
		for j := range payload {
			state = state*6364136223846793005 + 1442695040888963407
			payload[j] = byte(state >> 33)
		}
		if len(payload) > 0 {
			payload[0] = byte(i)
		}
		if len(payload) > 1 {
			payload[1] = byte(i >> 8)
		}
		if _, err := writer.Append(payload); err != nil {
			_ = writer.Close()
			return err
		}
	}
	size := writer.Size()
	if err := writer.Close(); err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{
		"path":    *path,
		"records": *records,
		"payload": *payloadSize,
		"bytes":   size,
	})
}
