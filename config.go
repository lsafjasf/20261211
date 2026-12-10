package tracing

import (
	"errors"
	"sync/atomic"
	"time"
)

// Config 为采样与缓冲的运行时配置。该结构整体不可变，
// 更新通过 Store 替换指针完成，读路径无锁。
type Config struct {
	// SampleRate 为根 Span 的采样概率，取值 [0,1]。
	SampleRate float64

	// BufferBytes 为追踪缓冲内存上限（字节），必须 >= 1024。
	BufferBytes int

	// Version 单调递增，用于观测配置是否生效；外部源可填修改时间戳。
	Version uint64

	// UpdatedAt 为配置生成时间，仅用于诊断。
	UpdatedAt time.Time
}

// Validate 检查配置取值是否合法。
func (c Config) Validate() error {
	if c.SampleRate < 0 || c.SampleRate > 1 {
		return errors.New("tracing: SampleRate 必须位于 [0,1]")
	}
	if c.BufferBytes < 1024 {
		return errors.New("tracing: BufferBytes 不得小于 1024")
	}
	return nil
}

// 缺省缓冲上限：约 59 MB，远低于 256 MB 红线。
const defaultBufferBytes = 64 * 1024 * 1024

// DefaultConfig 返回一份可用的缺省配置。
func DefaultConfig() Config {
	return Config{
		SampleRate:  0.1,
		BufferBytes: defaultBufferBytes,
		Version:     1,
		UpdatedAt:   time.Now(),
	}
}

// configStore 以原子指针持有当前配置，读多写少、无锁读取。
type configStore struct {
	cur atomic.Pointer[Config]
}

func newConfigStore(c Config) *configStore {
	s := &configStore{}
	s.cur.Store(&c)
	return s
}

// load 返回当前配置指针，调用方不得修改返回值。
func (s *configStore) load() *Config {
	return s.cur.Load()
}

// store 校验并原子替换配置，非法配置被拒绝并返回错误，旧配置继续生效。
func (s *configStore) store(c Config) error {
	if err := c.Validate(); err != nil {
		return err
	}
	if c.Version == 0 {
		c.Version = s.load().Version + 1
	}
	if c.UpdatedAt.IsZero() {
		c.UpdatedAt = time.Now()
	}
	s.cur.Store(&c)
	return nil
}

// ConfigProvider 为外部配置源抽象。返回的 Config 必须通过 Validate。
type ConfigProvider interface {
	Load() (Config, error)
}

// Watcher 周期性轮询 ConfigProvider 并热更新配置。
type Watcher struct {
	store    *configStore
	provider ConfigProvider
	interval time.Duration

	stop   chan struct{}
	done   chan struct{}
	errors atomic.Pointer[error]
}

// NewWatcher 创建轮询器；interval 决定配置生效延迟上界。
// 满足“1 秒内生效”建议传入 200ms~500ms。
func NewWatcher(store *configStore, provider ConfigProvider, interval time.Duration) *Watcher {
	if interval <= 0 {
		interval = 200 * time.Millisecond
	}
	return &Watcher{
		store:    store,
		provider: provider,
		interval: interval,
		stop:     make(chan struct{}),
		done:     make(chan struct{}),
	}
}

// Run 阻塞轮询直到 Stop 被调用，通常放入独立 goroutine。
func (w *Watcher) Run() {
	defer close(w.done)
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	for {
		select {
		case <-w.stop:
			return
		case <-ticker.C:
			w.refreshOnce()
		}
	}
}

// refreshOnce 立即拉取一次配置；拉取或校验失败时保留旧配置。
func (w *Watcher) refreshOnce() {
	cfg, err := w.provider.Load()
	if err != nil {
		w.errors.Store(&err)
		return
	}
	if err := w.store.store(cfg); err != nil {
		w.errors.Store(&err)
	}
}

// LastError 返回最近一次刷新错误，无错误时为 nil。
func (w *Watcher) LastError() error {
	if e := w.errors.Load(); e != nil {
		return *e
	}
	return nil
}

// Stop 终止轮询并等待 Run 退出。
func (w *Watcher) Stop() {
	select {
	case <-w.stop:
	default:
		close(w.stop)
	}
	<-w.done
}
