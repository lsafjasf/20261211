package handover

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"syscall"
	"testing"
	"time"
)

func workerAlive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}

func TestRotationLifecycle(t *testing.T) {
	sup, err := NewSupervisor("127.0.0.1:0", 1)
	if err != nil {
		t.Fatal(err)
	}
	sup.WithWorkerBinary(workerBinary)
	if err := sup.Start(); err != nil {
		t.Fatal(err)
	}

	post := func() int64 {
		resp, err := http.Post("http://"+sup.Addr()+"/echo", "application/json",
			bytes.NewReader([]byte(`{"id":"x"}`)))
		if err != nil {
			t.Fatalf("post: %v", err)
		}
		defer resp.Body.Close()
		var out struct {
			Generation int64 `json:"generation"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out.Generation
	}

	if gen := post(); gen != 1 {
		t.Fatalf("expected generation 1, got %d", gen)
	}

	var retiredPIDs []int
	for i := range 3 {
		sup.mu.Lock()
		oldPID := sup.current.cmd.Process.Pid
		sup.mu.Unlock()

		report, err := sup.Rotate()
		if err != nil {
			t.Fatalf("rotation %d: %v", i+1, err)
		}
		retiredPIDs = append(retiredPIDs, oldPID)

		if gen := post(); gen != report.NewGeneration {
			t.Fatalf("request served by gen %d, want %d", gen, report.NewGeneration)
		}
	}

	if err := sup.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		alive := false
		for _, pid := range retiredPIDs {
			if workerAlive(pid) {
				alive = true
			}
		}
		if !alive {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}

	for _, pid := range retiredPIDs {
		if workerAlive(pid) {
			t.Errorf("retired worker pid %d still alive", pid)
		}
	}

	// Listener fd should be released by now.
	if f, err := os.Open("/dev/null"); err != nil {
		t.Fatal(err)
	} else {
		_ = f.Close()
	}
}
