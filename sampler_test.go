package tracing

import (
	"math/rand/v2"
	"testing"
)

func TestRateToThresholdBoundaries(t *testing.T) {
	if got := rateToThreshold(0); got != 0 {
		t.Fatalf("rate=0 threshold = %d, want 0", got)
	}
	if got := rateToThreshold(1); got != ^uint64(0) {
		t.Fatalf("rate=1 threshold = %d, want max uint64", got)
	}
	if got := rateToThreshold(-0.5); got != 0 {
		t.Fatalf("negative rate threshold = %d, want 0", got)
	}
	if got := rateToThreshold(1.5); got != ^uint64(0) {
		t.Fatalf("rate>1 threshold = %d, want max uint64", got)
	}
}

func TestProbabilisticSamplerRate(t *testing.T) {
	cases := []float64{0.0, 0.1, 0.25, 0.5, 0.9, 1.0}
	for _, rate := range cases {
		t.Run("", func(t *testing.T) {
			store := newConfigStore(Config{SampleRate: rate, BufferBytes: 1 << 20})
			sampler := NewProbabilisticSampler(store)

			const n = 200000
			var recorded int
			rng := rand.New(rand.NewPCG(1, 2))
			for i := 0; i < n; i++ {
				sc := SpanContext{}
				putUint64(sc.TraceID[8:], rng.Uint64())
				if sampler.Decide(sc) == DecisionRecord {
					recorded++
				}
			}
			got := float64(recorded) / n
			tolerance := 0.02
			if rate == 0 || rate == 1 {
				tolerance = 0
			}
			if diff := got - rate; diff > tolerance || diff < -tolerance {
				t.Fatalf("rate=%v observed=%v outside tolerance %v", rate, got, tolerance)
			}
		})
	}
}

func TestSamplerDeterministicForTraceID(t *testing.T) {
	store := newConfigStore(Config{SampleRate: 0.3, BufferBytes: 1 << 20})
	sampler := NewProbabilisticSampler(store)
	sc := SpanContext{TraceID: TraceID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}}
	first := sampler.Decide(sc)
	for i := 0; i < 100; i++ {
		if sampler.Decide(sc) != first {
			t.Fatal("同一 TraceID 的采样决策不稳定")
		}
	}
}

func TestSamplerHotSwap(t *testing.T) {
	store := newConfigStore(Config{SampleRate: 0.0, BufferBytes: 1 << 20})
	sampler := NewProbabilisticSampler(store)

	sc := SpanContext{}
	putUint64(sc.TraceID[8:], 12345)
	if sampler.Decide(sc) != DecisionDrop {
		t.Fatal("rate=0 时不应采样")
	}

	if err := store.store(Config{SampleRate: 1.0, BufferBytes: 1 << 20, Version: 2}); err != nil {
		t.Fatal(err)
	}
	sampler.Update()
	if sampler.Decide(sc) != DecisionRecord {
		t.Fatal("热切换到 rate=1 后应全部采样")
	}
}

func TestConfigValidationAndRejection(t *testing.T) {
	store := newConfigStore(Config{SampleRate: 0.1, BufferBytes: 1 << 20})
	if err := store.store(Config{SampleRate: 2, BufferBytes: 1 << 20}); err == nil {
		t.Fatal("非法采样率应被拒绝")
	}
	if got := store.load().SampleRate; got != 0.1 {
		t.Fatalf("非法配置不应覆盖旧配置, got rate=%v", got)
	}
	if err := store.store(Config{SampleRate: 0.5, BufferBytes: 10}); err == nil {
		t.Fatal("过小缓冲应被拒绝")
	}
}
