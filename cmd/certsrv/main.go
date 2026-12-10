package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"certsrv"
)

func main() {
	listenAddr := flag.String("listen", ":8443", "TLS listen address")
	controlAddr := flag.String("control", ":8444", "control-plane HTTP listen address")
	retireTTL := flag.Duration("retire-ttl", 30*time.Minute, "coexistence window before an old generation is unloaded")
	flag.Parse()

	metrics := certsrv.NewMetrics()

	firstCert, err := certsrv.GenerateSelfSigned("gen-1")
	if err != nil {
		log.Fatalf("generate initial certificate: %v", err)
	}
	manager, err := certsrv.NewManager(
		certsrv.Generation{ID: "gen-1", Certificate: firstCert},
		certsrv.WithRetireTTL(*retireTTL),
		certsrv.WithMetrics(metrics),
	)
	if err != nil {
		log.Fatalf("create certificate manager: %v", err)
	}
	defer manager.Stop()

	server := certsrv.NewServer(manager, metrics, certsrv.EchoHandler)

	tlsListener, err := net.Listen("tcp", *listenAddr)
	if err != nil {
		log.Fatalf("listen %s: %v", *listenAddr, err)
	}
	go func() {
		log.Printf("TLS echo server listening on %s (active generation %s)", *listenAddr, manager.ActiveGeneration())
		if err := server.Serve(tlsListener); err != nil && !errors.Is(err, net.ErrClosed) {
			log.Fatalf("tls serve: %v", err)
		}
	}()

	control := &http.Server{
		Addr:    *controlAddr,
		Handler: certsrv.ControlHandler(manager, metrics),
	}
	go func() {
		log.Printf("control plane listening on %s (POST /rotate, GET /status, GET /metrics)", *controlAddr)
		if err := control.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("control serve: %v", err)
		}
	}()

	signalCh := make(chan os.Signal, 1)
	signal.Notify(signalCh, syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM)

	rootCtx, stop := context.WithCancel(context.Background())
	defer stop()

	for {
		select {
		case sig := <-signalCh:
			switch sig {
			case syscall.SIGHUP:
				nextID := time.Now().Format("gen-20060102-150405.000")
				cert, err := certsrv.GenerateSelfSigned(nextID)
				if err != nil {
					log.Printf("generate %s failed: %v", nextID, err)
					continue
				}
				if err := manager.Rotate(certsrv.Generation{ID: nextID, Certificate: cert}); err != nil {
					log.Printf("rotate to %s failed: %v", nextID, err)
					continue
				}
				log.Printf("rotated to %s; old generations retire after %s", nextID, *retireTTL)
			case syscall.SIGINT, syscall.SIGTERM:
				log.Printf("shutting down; established connections are drained for up to 10s")
				stop()
				shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
				_ = control.Shutdown(shutdownCtx)
				shutdownCancel()
				_ = tlsListener.Close()
				return
			}
		case <-rootCtx.Done():
			return
		}
	}
}
