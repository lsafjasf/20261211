package handover

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"sync/atomic"
	"time"
)

// RunWorker is the entry point of a generation process. One worker owns the
// listening socket only while it is the active generation.
func RunWorker(args []string) error {
	fs := flag.NewFlagSet("worker", flag.ContinueOnError)
	gen := fs.Int64("gen", 0, "generation id")
	controlFD := fs.Int("control-fd", 3, "control channel file descriptor")
	serviceMS := fs.Int("service-ms", 5, "per-request service time")
	if err := fs.Parse(args); err != nil {
		return err
	}

	ctrl := NewConn(*controlFD)
	defer ctrl.Close()

	if err := ctrl.Send(Msg{Type: MsgReady, Generation: *gen}); err != nil {
		return fmt.Errorf("signal ready: %w", err)
	}

	activate, files, err := ctrl.Recv()
	if err != nil {
		return fmt.Errorf("await activation: %w", err)
	}
	if activate.Type != MsgActivate || len(files) != 1 {
		return fmt.Errorf("expected activation with one FD, got %q/%d", activate.Type, len(files))
	}

	listener, err := net.FileListener(files[0])
	if err != nil {
		return fmt.Errorf("wrap listening fd: %w", err)
	}
	// FileListener duplicates the descriptor; the transport file is now spare.
	if err := files[0].Close(); err != nil {
		return err
	}

	var inflight atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/echo", func(w http.ResponseWriter, r *http.Request) {
		inflight.Add(1)
		defer inflight.Add(-1)

		var req struct {
			ID        string `json:"id"`
			EnqueueNS int64  `json:"enqueue_ns"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)

		time.Sleep(time.Duration(*serviceMS) * time.Millisecond)

		queueMS := int64(0)
		if req.EnqueueNS > 0 {
			queueMS = time.Since(time.Unix(0, req.EnqueueNS)).Milliseconds()
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":         req.ID,
			"generation": *gen,
			"inflight":   inflight.Load(),
			"queue_ms":   queueMS,
		})
	})

	server := &http.Server{Handler: mux}
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(listener) }()

	if err := ctrl.Send(Msg{Type: MsgAccepting, Generation: *gen}); err != nil {
		_ = server.Close()
		return fmt.Errorf("signal accepting: %w", err)
	}

	standdown, _, err := ctrl.Recv()
	if err != nil {
		_ = server.Close()
		return fmt.Errorf("await standdown: %w", err)
	}
	if standdown.Type != MsgStanddown {
		_ = server.Close()
		return fmt.Errorf("unexpected control msg %q", standdown.Type)
	}

	drainStart := time.Now()
	grace := time.Duration(standdown.GraceMS) * time.Millisecond
	if grace <= 0 {
		grace = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()

	// Stop accepting new connections immediately; established requests drain.
	shutdownErr := server.Shutdown(ctx)
	if errors.Is(shutdownErr, context.DeadlineExceeded) {
		_ = server.Close()
	}
	drainMS := time.Since(drainStart).Milliseconds()

	_ = ctrl.Send(Msg{
		Type:       MsgDrained,
		Generation: *gen,
		Inflight:   int(inflight.Load()),
		DrainMS:    drainMS,
	})

	if serveErrCh := <-serveErr; serveErrCh != nil && !errors.Is(serveErrCh, http.ErrServerClosed) {
		return serveErrCh
	}
	if shutdownErr != nil && !errors.Is(shutdownErr, context.DeadlineExceeded) {
		return shutdownErr
	}
	return nil
}
