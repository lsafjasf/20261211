package wal

import (
	"fmt"
	"time"
)

type Mode string

const (
	ModeFair Mode = "fair"
	ModeFIFO Mode = "fifo"
)

type Config struct {
	Path string
	Mode Mode

	// Sync makes a completed Append wait for one group commit fsync.
	Sync bool

	// ChunkBytes is the maximum payload size carried by one independently
	// framed WAL chunk. The fair scheduler rotates after each chunk.
	ChunkBytes int

	// SyncBytes and SyncInterval bound group-commit latency and batch size.
	SyncBytes    int
	SyncInterval time.Duration

	MaxPayloadBytes int
}

func DefaultConfig(path string) Config {
	return Config{
		Path:            path,
		Mode:            ModeFair,
		Sync:            true,
		ChunkBytes:      32 << 10,
		SyncBytes:       1 << 20,
		SyncInterval:    5 * time.Millisecond,
		MaxPayloadBytes: 64 << 20,
	}
}

func (c Config) normalized() (Config, error) {
	if c.Path == "" {
		return c, fmt.Errorf("wal: config Path is required")
	}
	if c.Mode == "" {
		c.Mode = ModeFair
	}
	if c.Mode != ModeFair && c.Mode != ModeFIFO {
		return c, fmt.Errorf("wal: unknown mode %q", c.Mode)
	}
	if c.ChunkBytes <= 0 {
		c.ChunkBytes = (32 << 10)
	}
	if c.ChunkBytes < 64 {
		c.ChunkBytes = 64
	}
	if c.SyncBytes <= 0 {
		c.SyncBytes = 1 << 20
	}
	if c.SyncInterval <= 0 {
		c.SyncInterval = 5 * time.Millisecond
	}
	if c.MaxPayloadBytes <= 0 {
		c.MaxPayloadBytes = 64 << 20
	}
	if c.MaxPayloadBytes > 1<<31-1 {
		return c, fmt.Errorf("wal: MaxPayloadBytes is too large for chunk length")
	}
	return c, nil
}
