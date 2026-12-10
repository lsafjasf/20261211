package seqalloc

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func initialSnapshot() Snapshot {
	return Snapshot{Epoch: 1, Leader: ClusterA, Next: 1}
}

func newTestAllocator(t *testing.T, mutate ...func(*ReplicaOptions)) *Allocator {
	t.Helper()
	ao := ReplicaOptions{Initial: initialSnapshot()}
	bo := ReplicaOptions{Initial: initialSnapshot()}
	for _, fn := range mutate {
		fn(&ao)
		fn(&bo)
	}
	a := NewMemoryReplica(ao)
	b := NewMemoryReplica(bo)
	alloc, err := New(a, b, Options{BatchDelay: 10 * time.Microsecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = alloc.Close() })
	return alloc
}

func allocOne(t *testing.T, a *Allocator, id string) uint64 {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	seq, err := a.Allocate(ctx, id)
	if err != nil {
		t.Fatalf("allocate %s: %v", id, err)
	}
	return seq
}

func TestSequentialContiguous(t *testing.T) {
	alloc := newTestAllocator(t)
	const count = 300
	got := make([]uint64, count)
	for i := range got {
		got[i] = allocOne(t, alloc, fmt.Sprintf("req-%d", i))
	}
	assertContiguous(t, got, 1)
	if st := alloc.Status(); st.Issued != count || st.Next != count+1 {
		t.Fatalf("unexpected status: %+v", st)
	}
}

func TestSwitchRollbackPreservesContiguousHighWater(t *testing.T) {
	alloc := newTestAllocator(t)
	var got []uint64
	for i := 0; i < 100; i++ {
		got = append(got, allocOne(t, alloc, fmt.Sprintf("a-%d", i)))
	}

	start := time.Now()
	if err := alloc.Switch(context.Background(), ClusterB); err != nil {
		t.Fatal(err)
	}
	switchTime := time.Since(start)
	if switchTime > SwitchBudget {
		t.Fatalf("switch took %v", switchTime)
	}
	for i := 0; i < 100; i++ {
		got = append(got, allocOne(t, alloc, fmt.Sprintf("b-%d", i)))
	}

	if err := alloc.Rollback(context.Background(), ClusterA); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100; i++ {
		got = append(got, allocOne(t, alloc, fmt.Sprintf("c-%d", i)))
	}

	assertContiguous(t, got, 1)
	st := alloc.Status()
	if st.Active != ClusterA || st.Switches != 2 || st.Rollbacks != 1 || st.Epoch != 3 {
		t.Fatalf("unexpected status: %+v", st)
	}
	if st.SwitchDuration > SwitchBudget {
		t.Fatalf("recorded switch duration %v", st.SwitchDuration)
	}
	sa, err := alloc.a.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	sb, err := alloc.b.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if sa != sb || sa.Next != 301 || sa.Epoch != 3 || sa.Leader != ClusterA {
		t.Fatalf("clusters diverged or high-water changed: a=%+v b=%+v", sa, sb)
	}
}

func TestOldEpochIsFencedAfterSwitch(t *testing.T) {
	alloc := newTestAllocator(t)
	_ = allocOne(t, alloc, "before-switch")
	if err := alloc.Switch(context.Background(), ClusterB); err != nil {
		t.Fatal(err)
	}
	state, err := alloc.a.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	stale := state
	stale.Epoch--
	stale.Leader = ClusterA
	stale.Next++
	stale.Revision++
	err = alloc.a.Prepare(context.Background(), 999, state.Revision, stale)
	if !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("old epoch was not fenced: %v", err)
	}
}

func TestConcurrentDuplicateIDGetsOneValue(t *testing.T) {
	alloc := newTestAllocator(t)
	const workers = 80
	var wg sync.WaitGroup
	values := make(chan uint64, workers)
	errs := make(chan error, workers)
	begin := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-begin
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			seq, err := alloc.Allocate(ctx, "same-business-request")
			if err != nil {
				errs <- err
				return
			}
			values <- seq
		}()
	}
	close(begin)
	wg.Wait()
	close(values)
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	var first uint64
	for seq := range values {
		if first == 0 {
			first = seq
		}
		if seq != first {
			t.Fatalf("duplicate id got %d and %d", first, seq)
		}
	}
	if first != 1 {
		t.Fatalf("got %d, want 1", first)
	}
	if next := allocOne(t, alloc, "next"); next != 2 {
		t.Fatalf("duplicate requests consumed extra values: next=%d", next)
	}
}

func TestIdempotentRequestAcrossRollback(t *testing.T) {
	alloc := newTestAllocator(t)
	first := allocOne(t, alloc, "stable-id")
	if err := alloc.Switch(context.Background(), ClusterB); err != nil {
		t.Fatal(err)
	}
	_ = allocOne(t, alloc, "other-id")
	if err := alloc.Rollback(context.Background(), ClusterA); err != nil {
		t.Fatal(err)
	}
	if again := allocOne(t, alloc, "stable-id"); again != first {
		t.Fatalf("request id reused with different value: first=%d again=%d", first, again)
	}
	if next := allocOne(t, alloc, "after-rollback"); next != 3 {
		t.Fatalf("unexpected next value: %d", next)
	}
	if st := alloc.Status(); st.Deduplicated != 1 {
		t.Fatalf("expected one deduplicated request, got %+v", st)
	}
}

func TestConcurrentClientsAcrossSwitch(t *testing.T) {
	alloc := newTestAllocator(t)
	const workers, perWorker = 12, 80
	var wg sync.WaitGroup
	errs := make(chan error, workers*perWorker)
	values := make(chan uint64, workers*perWorker)
	start := make(chan struct{})
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			<-start
			for i := 0; i < perWorker; i++ {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				seq, err := alloc.Allocate(ctx, fmt.Sprintf("%d/%d", worker, i))
				cancel()
				if err != nil {
					errs <- err
					continue
				}
				values <- seq
			}
		}(w)
	}
	close(start)
	time.Sleep(2 * time.Millisecond)
	switchStart := time.Now()
	if err := alloc.Switch(context.Background(), ClusterB); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(switchStart); elapsed > SwitchBudget {
		t.Fatalf("switch under load took %v", elapsed)
	}
	wg.Wait()
	close(errs)
	close(values)
	for err := range errs {
		t.Errorf("concurrent allocate: %v", err)
	}
	var got []uint64
	for seq := range values {
		got = append(got, seq)
	}
	if len(got) != workers*perWorker {
		t.Fatalf("got %d values, want %d", len(got), workers*perWorker)
	}
	assertContiguous(t, got, 1)
}

func TestPrepareFaultDoesNotConsumeSequence(t *testing.T) {
	var failed atomic.Bool
	a := NewMemoryReplica(ReplicaOptions{Initial: initialSnapshot()})
	b := NewMemoryReplica(ReplicaOptions{
		Initial: initialSnapshot(),
		Fault: func(op Op) error {
			if op == OpPrepare && failed.CompareAndSwap(false, true) {
				return errors.New("injected prepare failure")
			}
			return nil
		},
	})
	alloc, err := New(a, b, Options{BatchDelay: 10 * time.Microsecond})
	if err != nil {
		t.Fatal(err)
	}
	defer alloc.Close()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := alloc.Allocate(ctx, "retry-me"); err == nil {
		t.Fatal("expected injected prepare failure")
	}
	seq, err := alloc.Allocate(ctx, "retry-me")
	if err != nil {
		t.Fatal(err)
	}
	if seq != 1 {
		t.Fatalf("failed proposal consumed a sequence: got %d", seq)
	}
}

func TestCommitFaultRollsForwardWithoutGap(t *testing.T) {
	var failed atomic.Bool
	a := NewMemoryReplica(ReplicaOptions{Initial: initialSnapshot()})
	b := NewMemoryReplica(ReplicaOptions{
		Initial: initialSnapshot(),
		Fault: func(op Op) error {
			if op == OpCommit && failed.CompareAndSwap(false, true) {
				return errors.New("injected ambiguous commit")
			}
			return nil
		},
	})
	alloc, err := New(a, b, Options{BatchDelay: 10 * time.Microsecond})
	if err != nil {
		t.Fatal(err)
	}
	defer alloc.Close()
	if got := allocOne(t, alloc, "commit-fault"); got != 1 {
		t.Fatalf("got %d", got)
	}
	if got := allocOne(t, alloc, "next"); got != 2 {
		t.Fatalf("gap after roll-forward: got %d", got)
	}
}

func assertContiguous(t *testing.T, got []uint64, first uint64) {
	t.Helper()
	sort.Slice(got, func(i, j int) bool { return got[i] < got[j] })
	if len(got) == 0 {
		return
	}
	for i, seq := range got {
		want := first + uint64(i)
		if seq != want {
			t.Fatalf("value[%d]=%d, want %d", i, seq, want)
		}
	}
}
