package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"searchswitch/internal/httpapi"
	"searchswitch/internal/rollout"
	"searchswitch/internal/search"
)

func main() {
	addr := flag.String("addr", ":8080", "HTTP listen address")
	docsPath := flag.String("docs", "testdata/docs.json", "JSON document corpus")
	rampDuration := flag.Duration("ramp", rollout.DefaultRampDuration, "rollout duration (max 10s)")
	batchPercent := flag.Int("batch", 5, "traffic increment per batch")
	retention := flag.Duration("retention", rollout.DefaultRetention, "old-view rollback window")
	maxP99 := flag.Duration("max-p99", rollout.DefaultMaxP99, "rollout p99 guard")
	autoRamp := flag.Bool("auto-ramp", true, "start the traffic ramp after startup")
	flag.Parse()

	docs, err := loadDocuments(*docsPath)
	if err != nil {
		log.Fatal(err)
	}
	oldView, err := search.NewView("old", docs)
	if err != nil {
		log.Fatal(err)
	}
	newView, err := search.SharedView("new", oldView)
	if err != nil {
		log.Fatal(err)
	}
	if err := search.VerifyEquivalent(oldView, newView); err != nil {
		log.Fatal(err)
	}
	router, err := rollout.NewRouter(rollout.Config{
		RampDuration: *rampDuration,
		BatchPercent: *batchPercent,
		MaxP99:       *maxP99,
		Retention:    *retention,
	}, oldView, newView)
	if err != nil {
		log.Fatal(err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *autoRamp {
		go func() {
			if err := router.Ramp(ctx); err != nil && !errors.Is(err, context.Canceled) {
				log.Printf("traffic ramp stopped: %v", err)
			}
		}()
	}

	server := &http.Server{
		Addr:              *addr,
		Handler:           httpapi.New(router).Handler(),
		ReadHeaderTimeout: 2 * time.Second,
		ReadTimeout:       5 * time.Second,
		WriteTimeout:      5 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	go func() {
		log.Printf("searchd listening on %s (%d documents)", *addr, len(docs))
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		log.Printf("shutdown: %v", err)
	}
}

func loadDocuments(path string) ([]search.Document, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	decoder := json.NewDecoder(file)
	var docs []search.Document
	if err := decoder.Decode(&docs); err != nil {
		return nil, err
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return nil, errors.New("document file must contain one JSON array")
	}
	return docs, nil
}
