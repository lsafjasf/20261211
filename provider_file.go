package tracing

import (
	"encoding/json"
	"os"
	"time"
)

// FileProvider 从 JSON 文件读取配置，配合 Watcher 轮询实现
// “改文件即生效”的热切换。文件格式见 MarshalConfig。
type FileProvider struct {
	path string
}

// NewFileProvider 创建文件配置源。
func NewFileProvider(path string) *FileProvider {
	return &FileProvider{path: path}
}

// fileConfig 为磁盘上的 JSON 表示，字段名对外稳定。
type fileConfig struct {
	SampleRate  float64 `json:"sample_rate"`
	BufferBytes int     `json:"buffer_bytes"`
	Version     uint64  `json:"version,omitempty"`
}

// Load 实现 ConfigProvider。
func (p *FileProvider) Load() (Config, error) {
	raw, err := os.ReadFile(p.path)
	if err != nil {
		return Config{}, err
	}
	var fc fileConfig
	if err := json.Unmarshal(raw, &fc); err != nil {
		return Config{}, err
	}
	return Config{
		SampleRate:  fc.SampleRate,
		BufferBytes: fc.BufferBytes,
		Version:     fc.Version,
		UpdatedAt:   time.Now(),
	}, nil
}

// WriteConfigFile 把配置序列化到磁盘，便于演示与运维脚本写入。
func WriteConfigFile(path string, cfg Config) error {
	fc := fileConfig{
		SampleRate:  cfg.SampleRate,
		BufferBytes: cfg.BufferBytes,
		Version:     cfg.Version,
	}
	data, err := json.MarshalIndent(fc, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}
