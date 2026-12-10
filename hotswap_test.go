package tracing

import (
	"context"
	"sync"
	"testing"
	"time"
)

// manualProvider 是测试用可控配置源。
type manualProvider struct {
	mu  sync.RWMutex
	cfg Config
	err error
}

func (m *manualProvider) Load() (Config, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.err != nil {
		return Config{}, m.err
	}
	return m.cfg, nil
}

func (m *manualProvider) set(cfg Config) {
	m.mu.Lock()
	m.cfg = cfg
	m.mu.Unlock()
}

func (m *manualProvider) fail(err error) {
	m.mu.Lock()
	m.err = err
	m.mu.Unlock()
}

// TestHotSwapEffectiveWithinOneSecond 验证 SLO：配置变更后 1 秒内生效。
func TestHotSwapEffectiveWithinOneSecond(t *testing.T) {
	tr, _ := newTestTracer(t, 0.0, 1<<20)

	provider := &manualProvider{cfg: Config{SampleRate: 0.0, BufferBytes: 1 << 20}}
	watcher := NewWatcher(tr.Store(), provider, 50*time.Millisecond)
	go watcher.Run()
	t.Cleanup(watcher.Stop)

	// 等待 watcher 稳定轮询。
	time.Sleep(120 * time.Millisecond)

	// 外部配置源切到全量采样，并让 tracer 跟随刷新阈值。
	start := time.Now()
	provider.set(Config{SampleRate: 1.0, BufferBytes: 1 << 20, Version: 99})

	deadline := time.Now().Add(time.Second)
	effective := false
	for time.Now().Before(deadline) {
		tr.OnConfigRefreshed()
		if tr.CurrentConfig().Version == 99 {
			effective = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	elapsed := time.Since(start)
	if !effective {
		t.Fatal("配置在 1 秒内未生效")
	}

	// 生效后新建的根 Span 必须全部采样。
	_, sp := tr.Start(context.Background(), "after-swap")
	if !sp.IsSampled() {
		t.Fatal("新配置未作用于新建 Trace")
	}
	sp.End()
	t.Logf("配置生效耗时 %v（SLO 1s）", elapsed)
}

// TestInFlightTraceUnaffectedBySwap 直接验证在途 Trace 的决策不变。
func TestInFlightTraceUnaffectedBySwap(t *testing.T) {
	tr, _ := newTestTracer(t, 1.0, 1<<20)

	ctx, root := tr.Start(context.Background(), "root")
	// 根决策已做出（采样），随后切到完全不采样。
	if err := tr.UpdateConfig(Config{SampleRate: 0, BufferBytes: 1 << 20}); err != nil {
		t.Fatal(err)
	}
	_, child := tr.Start(ctx, "child")
	if !child.IsSampled() {
		t.Fatal("在途 Trace 的子 Span 被新配置撕裂")
	}
	child.End()
	root.End()

	// 切换后新建的根 Trace 则不应采样。
	_, other := tr.Start(context.Background(), "other-root")
	if other.IsSampled() {
		t.Fatal("切换后新建 Trace 仍按旧配置采样")
	}
	other.End()
}

// TestWatcherKeepsOldConfigOnProviderError 保证坏配置不影响在线服务。
func TestWatcherKeepsOldConfigOnProviderError(t *testing.T) {
	tr, _ := newTestTracer(t, 0.3, 1<<20)
	provider := &manualProvider{cfg: Config{SampleRate: 0.3, BufferBytes: 1 << 20}}
	watcher := NewWatcher(tr.Store(), provider, 20*time.Millisecond)
	go watcher.Run()
	defer watcher.Stop()

	provider.fail(errBoom)
	time.Sleep(80 * time.Millisecond)
	if watcher.LastError() == nil {
		t.Fatal("应记录 provider 错误")
	}
	if got := tr.CurrentConfig().SampleRate; got != 0.3 {
		t.Fatalf("provider 出错后旧配置被破坏, rate=%v", got)
	}
}

var errBoom = boomError{}

type boomError struct{}

func (boomError) Error() string { return "boom" }
