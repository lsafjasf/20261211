package rollout

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"searchswitch/internal/search"
)

func TestQueryP99StaysUnderSLO(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping load test in short mode")
	}
	docs := make([]search.Document, 5000)
	topics := []string{"search", "index", "traffic", "latency", "rollback", "storage", "query", "shard"}
	for i := range docs {
		docs[i] = search.Document{
			ID: fmt.Sprintf("doc-%05d", i),
			Text: fmt.Sprintf("%s %s immutable snapshot %d",
				topics[i%len(topics)], topics[(i+3)%len(topics)], i),
		}
	}

	oldView, err := search.NewView("old", docs)
	if err != nil {
		t.Fatal(err)
	}
	newView, err := search.SharedView("new", oldView)
	if err != nil {
		t.Fatal(err)
	}
	router, err := NewRouter(Config{
		RampDuration:      time.Millisecond,
		BatchPercent:      100,
		MinLatencySamples: 1_000_000,
	}, oldView, newView)
	if err != nil {
		t.Fatal(err)
	}
	if err := router.Ramp(context.Background()); err != nil {
		t.Fatal(err)
	}

	const (
		workers   = 16
		perWorker = 1250
	)
	var wg sync.WaitGroup
	wg.Add(workers)
	for worker := 0; worker < workers; worker++ {
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				_, err := router.Query(context.Background(), QueryRequest{
					RequestID: fmt.Sprintf("load-%d-%d", worker, i),
					Query:     strings.Join(topics[(worker+i)%len(topics):], " "),
					Limit:     20,
				})
				if err != nil {
					t.Errorf("query: %v", err)
					return
				}
			}
		}(worker)
	}
	wg.Wait()

	status := router.Status()
	if status.LatencySamples == 0 {
		t.Fatal("no latency samples recorded")
	}
	if status.P99Milliseconds > 100 {
		t.Fatalf("query p99 = %.3f ms, want <= 100 ms", status.P99Milliseconds)
	}
	t.Logf("query p99 = %.3f ms over %d samples", status.P99Milliseconds, status.LatencySamples)
}

func BenchmarkQuery(b *testing.B) {
	docs := make([]search.Document, 5000)
	for i := range docs {
		docs[i] = search.Document{
			ID:   fmt.Sprintf("doc-%05d", i),
			Text: fmt.Sprintf("search index traffic latency snapshot %d", i),
		}
	}
	view, err := search.NewView("bench", docs)
	if err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			_, _ = view.Query(context.Background(), "search index", 20)
		}
	})
}
