package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"handover/internal/handover"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "worker" {
		if err := handover.RunWorker(os.Args[2:]); err != nil {
			log.Fatalf("worker: %v", err)
		}
		return
	}
	if err := runSupervisor(os.Args[1:]); err != nil {
		log.Fatalf("supervisor: %v", err)
	}
}

func runSupervisor(args []string) error {
	fs := flag.NewFlagSet("supervisor", flag.ContinueOnError)
	addr := fs.String("addr", "127.0.0.1:8080", "listen address")
	serviceMS := fs.Int("service-ms", 5, "per-request service time")
	if err := fs.Parse(args); err != nil {
		return err
	}

	sup, err := handover.NewSupervisor(*addr, *serviceMS)
	if err != nil {
		return err
	}
	if err := sup.Start(); err != nil {
		return err
	}
	log.Printf("supervisor listening on %s", sup.Addr())

	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM)
	for sig := range sigs {
		switch sig {
		case syscall.SIGHUP:
			report, err := sup.Rotate()
			if err != nil {
				log.Printf("rotation failed: %v", err)
				continue
			}
			log.Printf("rotation gen %d -> %d: switch=%dms drain=%dms total=%dms",
				report.OldGeneration, report.NewGeneration, report.SwitchMS, report.DrainMS, report.TotalMS)
		case syscall.SIGINT, syscall.SIGTERM:
			signal.Stop(sigs)
			if err := sup.Close(); err != nil {
				return fmt.Errorf("shutdown: %w", err)
			}
			log.Print("supervisor stopped")
			return nil
		}
	}
	return nil
}
