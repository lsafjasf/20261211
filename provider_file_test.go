package tracing

import (
	"path/filepath"
	"testing"
	"time"
)

func TestFileProviderLoadAndHotSwap(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tracing.json")

	initial := Config{SampleRate: 0.2, BufferBytes: 1 << 20, Version: 1}
	if err := WriteConfigFile(path, initial); err != nil {
		t.Fatal(err)
	}

	provider := NewFileProvider(path)
	loaded, err := provider.Load()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.SampleRate != 0.2 || loaded.BufferBytes != 1<<20 {
		t.Fatalf("文件配置加载错误: %+v", loaded)
	}

	tr, _ := newTestTracer(t, 0.2, 1<<20)
	watcher := NewWatcher(tr.Store(), provider, 30*time.Millisecond)
	go watcher.Run()
	defer watcher.Stop()

	// 改写文件模拟运维侧热切换。
	next := Config{SampleRate: 0.75, BufferBytes: 1 << 20, Version: 2}
	if err := WriteConfigFile(path, next); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		tr.OnConfigRefreshed()
		if tr.CurrentConfig().SampleRate == 0.75 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("文件热切换未在 1 秒内生效")
}
