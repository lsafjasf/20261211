package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"walmap/internal/wal"
)

func runGenerate(args []string) error {
	fs := flag.NewFlagSet("generate", flag.ContinueOnError)
	dir := fs.String("dir", "./wal", "WAL output directory")
	txns := fs.Int("txns", 1000, "number of transactions")
	groups := fs.Int("groups-per-tx", 3, "record groups per transaction")
	payload := fs.Int("payload", 256, "payload bytes per group")
	segmentBytes := fs.Int64("segment-bytes", wal.DefaultSegBytes, "target bytes per segment")
	manifestPath := fs.String("manifest", "", "optional manifest JSON path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	manifest, err := wal.Generate(wal.GenerateOptions{
		Dir:               *dir,
		Transactions:      *txns,
		GroupsPerTxn:      *groups,
		PayloadBytes:      *payload,
		TargetSegmentSize: *segmentBytes,
	})
	if err != nil {
		return err
	}
	if *manifestPath != "" {
		if err := writeJSON(*manifestPath, manifest); err != nil {
			return err
		}
	}
	var bytes int64
	for _, seg := range manifest.Segments {
		bytes += seg.Size
	}
	fmt.Printf("generated dir=%s segments=%d groups=%d txns=%d bytes=%d\n",
		*dir, len(manifest.Segments), len(manifest.Groups), len(manifest.Transactions), bytes)
	return nil
}

func writeJSON(path string, value any) error {
	if path == "-" {
		encoder := json.NewEncoder(os.Stdout)
		encoder.SetEscapeHTML(false)
		return encoder.Encode(value)
	}
	tmp := path + ".tmp"
	file, err := os.Create(tmp)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(file)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		file.Close()
		os.Remove(tmp)
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		os.Remove(tmp)
		return err
	}
	if err := file.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}
