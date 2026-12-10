package walfence

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

const metadataFileName = "generation.json"

type generationMetadata struct {
	Version           int       `json:"version"`
	CurrentGeneration uint64    `json:"current_generation"`
	BoundaryLSN       uint64    `json:"boundary_lsn"`
	Reason            string    `json:"reason"`
	UpdatedAt         time.Time `json:"updated_at"`
}

func writeGenerationMetadata(dir string, meta generationMetadata) error {
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, ".generation.json.tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	f, err := os.OpenFile(tmp, os.O_RDWR, 0o600)
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	final := filepath.Join(dir, metadataFileName)
	if err := os.Rename(tmp, final); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return syncDirectory(dir)
}
