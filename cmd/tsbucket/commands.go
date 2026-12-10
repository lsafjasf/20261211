package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"tsbucket"
)

func runEncode(args []string) error {
	fs := flag.NewFlagSet("encode", flag.ContinueOnError)
	in := fs.String("in", "", "input text file (default stdin)")
	out := fs.String("out", "", "output binary file (default stdout)")
	widthText := fs.String("bucket-width", "1m",
		"bucket width as ns integer or Go duration")
	maxCount := fs.Int("max-count", 8_000_000, "maximum timestamps in one block")
	if err := fs.Parse(args); err != nil {
		return err
	}
	width, err := parseBucketWidth(*widthText)
	if err != nil {
		return err
	}
	raw, err := readInput(*in)
	if err != nil {
		return fmt.Errorf("read input: %w", err)
	}
	values, err := parseTimestampText(raw)
	if err != nil {
		return err
	}
	block, _, err := tsbucket.EncodeBlock(values,
		tsbucket.WithBucketWidth(width),
		tsbucket.WithEncodeLimits(tsbucket.Limits{MaxCount: *maxCount}))
	if err != nil {
		return err
	}
	return writeOutput(*out, block)
}

func runDecode(args []string) error {
	fs := flag.NewFlagSet("decode", flag.ContinueOnError)
	in := fs.String("in", "", "input TSB1 file (default stdin)")
	out := fs.String("out", "", "output text file (default stdout)")
	maxCount := fs.Int("max-count", 8_000_000, "maximum declared timestamps")
	monotonic := fs.Bool("monotonic", false, "reject negative deltas")
	if err := fs.Parse(args); err != nil {
		return err
	}
	data, err := readInput(*in)
	if err != nil {
		return fmt.Errorf("read input: %w", err)
	}
	dir := tsbucket.DirectionSigned
	if *monotonic {
		dir = tsbucket.DirectionNonDecreasing
	}
	values, _, err := tsbucket.DecodeBlock(data,
		tsbucket.WithDecodeLimits(tsbucket.Limits{MaxCount: *maxCount}),
		tsbucket.WithDirection(dir))
	if err != nil {
		return err
	}
	var buf []byte
	for _, v := range values {
		buf = append(buf, fmt.Appendf(nil, "%d\n", v)...)
	}
	return writeOutput(*out, buf)
}

type validateResponse struct {
	Error  *tsbucket.Error       `json:"error,omitempty"`
	Report *tsbucket.BlockReport `json:"report,omitempty"`
	Valid  bool                  `json:"valid"`
}

func runValidate(args []string) error {
	fs := flag.NewFlagSet("validate", flag.ContinueOnError)
	in := fs.String("in", "", "input TSB1 file (default stdin)")
	monotonic := fs.Bool("monotonic", false, "reject negative deltas")
	if err := fs.Parse(args); err != nil {
		return err
	}
	data, err := readInput(*in)
	if err != nil {
		return fmt.Errorf("read input: %w", err)
	}
	opts := []tsbucket.DecodeOption{}
	if *monotonic {
		opts = append(opts, tsbucket.RejectNegativeDeltas())
	}
	values, report, err := tsbucket.DecodeBlock(data, opts...)
	resp := validateResponse{}
	if err != nil {
		resp.Valid = false
		if e, ok := err.(*tsbucket.Error); ok {
			resp.Error = e
		} else {
			return err
		}
	} else {
		_ = values
		resp.Valid = true
		resp.Report = report
	}
	out, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	out = append(out, '\n')
	if _, err := os.Stdout.Write(out); err != nil {
		return err
	}
	if !resp.Valid {
		return fmt.Errorf("%s", resp.Error.Error())
	}
	return nil
}
