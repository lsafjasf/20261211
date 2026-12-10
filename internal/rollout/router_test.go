package rollout

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"searchswitch/internal/search"
)

type fakeView struct {
	name     string
	fp       string
	bytes    int64
	delay    time.Duration
	queries  atomic.Uint64
	readOnly atomic.Bool
}

func (v *fakeView) Name() string        { return v.name }
func (v *fakeView) Fingerprint() string { return v.fp }
func (v *fakeView) MemoryBytes() int64  { return v.bytes }
func (v *fakeView) SetReadOnly()        { v.readOnly.Store(true) }
func (v *fakeView) ReadOnly() bool      { return v.readOnly.Load() }
func (v *fakeView) Query(ctx context.Context, _ string, _ int) ([]search.Hit, error) {
	v.queries.Add(1)
	if v.delay > 0 {
		select {
		case <-time.After(v.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return []search.Hit{{ID: v.name}}, nil
}

func fakePair() (*fakeView, *fakeView) {
	return &fakeView{name: "old", fp: "same", bytes: 1000},
		&fakeView{name: "new", fp: "same", bytes: 250}
}

func TestSingleRequestHitsExactlyOneView(t *testing.T) {
	oldView, newView := fakePair()
	router, err := NewRouter(Config{
		RampDuration:      40 * time.Millisecond,
		BatchPercent:      10,
		MinLatencySamples: 100000,
	}, oldView, newView)
	if err != nil {
		t.Fatal(err)
	}

	done := router.StartRamp(context.Background())
	const requests = 5000
	var wg sync.WaitGroup
	wg.Add(requests)
	for i := 0; i < requests; i++ {
		go func(i int) {
			defer wg.Done()
			response, err := router.Query(context.Background(), QueryRequest{
				RequestID: "request-" + strconv.Itoa(i),
				Query:     "q",
			})
			if err != nil {
				t.Errorf("query: %v", err)
				return
			}
			if response.View != "old" && response.View != "new" {
				t.Errorf("unexpected view %q", response.View)
			}
		}(i)
	}
	wg.Wait()
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	got := oldView.queries.Load() + newView.queries.Load()
	if got != requests {
		t.Fatalf("view queries = %d, want %d", got, requests)
	}
	status := router.Status()
	if status.Requests != requests || status.OldRequests+status.NewRequests != requests {
		t.Fatalf("status counters = %#v", status)
	}
}

func TestRouterRejectsStorageAndFingerprintMismatch(t *testing.T) {
	oldView, newView := fakePair()
	newView.bytes = 251
	if _, err := NewRouter(Config{}, oldView, newView); err == nil {
		t.Fatal("expected storage budget rejection")
	}

	oldView, newView = fakePair()
	newView.fp = "different"
	if _, err := NewRouter(Config{}, oldView, newView); err == nil {
		t.Fatal("expected fingerprint rejection")
	}

	oldView, newView = fakePair()
	if _, err := NewRouter(Config{RampDuration: MaxRampDuration + time.Millisecond}, oldView, newView); err == nil {
		t.Fatal("expected ramp duration rejection")
	}
}

func TestP99GuardRollsBack(t *testing.T) {
	oldView, newView := fakePair()
	newView.delay = 5 * time.Millisecond
	router, err := NewRouter(Config{
		RampDuration:      200 * time.Millisecond,
		BatchPercent:      50,
		MaxP99:            time.Millisecond,
		MinLatencySamples: 2,
	}, oldView, newView)
	if err != nil {
		t.Fatal(err)
	}

	done := router.StartRamp(context.Background())
	waitFor(t, 100*time.Millisecond, func() bool {
		return router.Status().NewWeightPercent >= 50
	})
	var ids []string
	for i := 0; len(ids) < 20; i++ {
		id := "slow-" + strconv.Itoa(i)
		if requestBucket(id) < 5000 {
			ids = append(ids, id)
		}
	}
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			_, _ = router.Query(context.Background(), QueryRequest{RequestID: id, Query: "q"})
		}(id)
	}
	wg.Wait()

	err = <-done
	if !errors.Is(err, ErrP99Exceeded) {
		t.Fatalf("ramp error = %v, want ErrP99Exceeded", err)
	}
	status := router.Status()
	if status.Phase != PhaseRolledBack || status.NewWeightPercent != 0 {
		t.Fatalf("status = %#v, want rolled back at 0%%", status)
	}
}
