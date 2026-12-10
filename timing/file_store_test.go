package timing

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestFileStoreCrossProcessFence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "leases.json")
	parent, err := OpenFileStore(path)
	if err != nil {
		t.Fatal(err)
	}
	lease, ok, err := parent.TryAcquire("shared-task", "parent", 10*time.Second)
	if err != nil || !ok {
		t.Fatalf("parent acquire: %v %v", ok, err)
	}

	cmd := exec.Command(os.Args[0], "-test.run=TestFileStoreHelper")
	cmd.Env = append(os.Environ(),
		"TIMING_FILE_STORE_HELPER=1",
		"TIMING_FILE_STORE="+path,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("helper failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "acquired=false") {
		t.Fatalf("child acquired the parent lease:\n%s", out)
	}

	valid, err := parent.Valid(lease)
	if err != nil || !valid {
		t.Fatalf("parent lease invalid after child: %v %v", valid, err)
	}
	if completed, err := parent.Complete("shared-task", lease); err != nil || !completed {
		t.Fatalf("parent complete: %v %v", completed, err)
	}
}

func TestFileStoreHelper(t *testing.T) {
	if os.Getenv("TIMING_FILE_STORE_HELPER") != "1" {
		return
	}
	store, err := OpenFileStore(os.Getenv("TIMING_FILE_STORE"))
	if err != nil {
		t.Fatal(err)
	}
	_, acquired, err := store.TryAcquire("shared-task", "child", 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("acquired=%t now=%d\n", acquired, store.Now().UnixNano())
}

func TestFileStoreOnlineDrift(t *testing.T) {
	path := filepath.Join(t.TempDir(), "leases.json")
	store, err := OpenFileStore(path)
	if err != nil {
		t.Fatal(err)
	}

	start := store.Now()
	startMono := systemMono(time.Now())
	const drift = 0.02
	for i := 0; i < 24; i++ {
		time.Sleep(10 * time.Millisecond)
		mono := systemMono(time.Now())
		reference := start.Add(time.Duration(float64(mono-startMono) * (1 + drift)))
		accepted, err := store.ObserveReference(ReferenceSample{
			Remote:   reference,
			Sent:     mono - time.Millisecond,
			Received: mono,
		})
		if err != nil {
			t.Fatal(err)
		}
		if !accepted {
			t.Fatalf("sample %d rejected", i)
		}
	}
	ppm, err := store.RatePPM()
	if err != nil {
		t.Fatal(err)
	}
	if ppm < 15_000 || ppm > 25_000 {
		t.Fatalf("drift estimate %.0f ppm, want about 20000", ppm)
	}

	lease, ok, err := store.TryAcquire("after-drift", "owner", 2*time.Second)
	if err != nil || !ok {
		t.Fatalf("acquire after drift: %v %v", ok, err)
	}
	if valid, err := store.Valid(lease); err != nil || !valid {
		t.Fatalf("lease invalid: %v %v", valid, err)
	}
}

func TestFileStoreRetainsLease(t *testing.T) {
	path := filepath.Join(t.TempDir(), "leases.json")
	store, err := OpenFileStore(path)
	if err != nil {
		t.Fatal(err)
	}
	lease, ok, err := store.TryAcquire("task", "owner", 5*time.Second)
	if err != nil || !ok {
		t.Fatalf("acquire: %v %v", ok, err)
	}
	if _, again, err := store.TryAcquire("task", "other", 5*time.Second); err != nil || again {
		t.Fatalf("duplicate acquire: %v %v", again, err)
	}
	valid, err := store.Valid(lease)
	if err != nil || !valid {
		t.Fatalf("valid: %v %v", valid, err)
	}
	if _, renewed, err := store.Renew(lease, 5*time.Second); err != nil || !renewed {
		t.Fatalf("renew: %v %v", renewed, err)
	}
	if completed, err := store.Complete("task", lease); err != nil || !completed {
		t.Fatalf("complete: %v %v", completed, err)
	}
	if done, err := store.IsCompleted("task"); err != nil || !done {
		t.Fatalf("completed flag: %v %v", done, err)
	}

	// Keep these assertions in the test output for easy diagnostics.
	t.Logf("lease token=%s", strconv.FormatUint(lease.Token, 10))
}
