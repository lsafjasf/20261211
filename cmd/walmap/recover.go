package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"walmap/internal/model"
	"walmap/internal/recover"
)

func runRecover(args []string) error {
	fs := flag.NewFlagSet("recover", flag.ContinueOnError)
	dir := fs.String("dir", "./wal", "WAL directory")
	reportPath := fs.String("report", "corruption-map.json", "corruption map JSON")
	out := fs.String("out", "recovered.bin", "recovered payload path or - for stdout")
	manifestPath := fs.String("manifest", "recovery-plan.json", "recovery plan JSON path or empty")
	allHealthy := fs.Bool("all-healthy", false, "recover every healthy transaction")
	var txns, segments, groups uintList
	fs.Var(&txns, "tx", "comma-separated transaction ids")
	fs.Var(&segments, "segments", "comma-separated segment ids")
	fs.Var(&groups, "groups", "comma-separated record group ids")
	skipUnhealthy := fs.Bool("skip-unhealthy", false, "skip unhealthy physical selections")
	if err := fs.Parse(args); err != nil {
		return err
	}
	reportFile, err := os.Open(*reportPath)
	if err != nil {
		return err
	}
	var report model.Report
	err = json.NewDecoder(reportFile).Decode(&report)
	reportFile.Close()
	if err != nil {
		return err
	}
	selection := recover.Selection{
		AllHealthy:    *allHealthy,
		Transactions:  txns,
		Segments:      segments,
		Groups:        groups,
		SkipUnhealthy: *skipUnhealthy,
	}

	var writer *bufio.Writer
	var file *os.File
	if *out == "-" {
		writer = bufio.NewWriter(os.Stdout)
	} else {
		file, err = os.Create(*out + ".tmp")
		if err != nil {
			return err
		}
		writer = bufio.NewWriterSize(file, 256<<10)
	}
	result, err := recover.Recover(context.Background(), *dir, &report, selection, writer)
	if err == nil {
		err = writer.Flush()
	}
	if file != nil {
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			os.Remove(*out + ".tmp")
		} else if renameErr := os.Rename(*out+".tmp", *out); renameErr != nil {
			err = renameErr
		}
	}
	if err != nil {
		return err
	}
	if *manifestPath != "" {
		if *out == "-" && *manifestPath == "-" {
			return fmt.Errorf("payload and recovery plan cannot both use stdout")
		}
		if err := writeJSON(*manifestPath, result); err != nil {
			return err
		}
	}
	destination := os.Stdout
	if *out == "-" {
		destination = os.Stderr
	}
	fmt.Fprintf(destination, "recovered groups=%d txns=%d bytes=%d partial_txns=%d\n",
		len(result.Groups), len(result.TransactionIDs), result.PayloadBytes, len(result.PartialTransactions))
	return nil
}
