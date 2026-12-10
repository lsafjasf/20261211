package handover

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var workerBinary string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "handover-test")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	workerBinary = filepath.Join(dir, "handover-worker")
	build := exec.Command("go", "build", "-o", workerBinary, "../../cmd/handover")
	build.Stdout = os.Stdout
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "build worker:", err)
		os.Exit(1)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

type loadStats struct {
	total       atomic.Int64
	failed      atomic.Int64
	queueMS     []int64
	queueMu     sync.Mutex
	generations sync.Map // request id -> generation id (duplicate detection)
	duplicates  atomic.Int64
}

func (s *loadStats) recordQueue(ms int64) {
	s.queueMu.Lock()
	s.queueMS = append(s.queueMS, ms)
	s.queueMu.Unlock()
}

func (s *loadStats) recordResponse(id string, gen int64) {
	if _, loaded := s.generations.LoadOrStore(id, gen); loaded {
		s.duplicates.Add(1)
	}
}

func startLoad(t *testing.T, addr string, clients int, stop <-chan struct{}) *loadStats {
	t.Helper()
	stats := &loadStats{}
	transport := &http.Transport{
		MaxIdleConnsPerHost: -1, // disable keep-alive reuse: one conn per request
		DisableKeepAlives:   true,
		DialContext:         (&net.Dialer{Timeout: 2 * time.Second}).DialContext,
	}
	client := &http.Client{Transport: transport, Timeout: 3 * time.Second}

	var wg sync.WaitGroup
	var counter atomic.Int64
	for range clients {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				id := strconv.FormatInt(counter.Add(1), 10)
				body, _ := json.Marshal(map[string]any{
					"id":         id,
					"enqueue_ns": time.Now().UnixNano(),
				})
				stats.total.Add(1)
				// A real client retries transient dial failures a bounded
				// number of times; the listen backlog makes these rare.
				var resp *http.Response
				var err error
				for attempt := 0; attempt < 3; attempt++ {
					resp, err = client.Post("http://"+addr+"/echo", "application/json", bytes.NewReader(body))
					if err == nil {
						break
					}
					time.Sleep(time.Duration(attempt+1) * 5 * time.Millisecond)
				}
				if err != nil {
					stats.failed.Add(1)
					continue
				}
				var out struct {
					ID         string `json:"id"`
					Generation int64  `json:"generation"`
					QueueMS    int64  `json:"queue_ms"`
				}
				decodeErr := json.NewDecoder(resp.Body).Decode(&out)
				_ = resp.Body.Close()
				if decodeErr != nil {
					stats.failed.Add(1)
					continue
				}
				stats.recordQueue(out.QueueMS)
				stats.recordResponse(out.ID, out.Generation)
			}
		}()
	}

	t.Cleanup(func() {
		wg.Wait()
		transport.CloseIdleConnections()
	})
	return stats
}
