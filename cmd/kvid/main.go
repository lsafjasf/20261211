package main

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/lsafjasf/20261211"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "kvid:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return usageError()
	}
	switch args[0] {
	case "encode":
		return encode(args[1:])
	case "decode":
		return decode(args[1:])
	case "check":
		return check(args[1:])
	case "migrate":
		return migrate(args[1:])
	case "bench":
		return bench(args[1:])
	default:
		return usageError()
	}
}

func usageError() error {
	return errors.New("usage: kvid <encode|decode|check|migrate|bench> [options]")
}

func encode(args []string) error {
	fs := flag.NewFlagSet("encode", flag.ContinueOnError)
	version := fs.Int("version", int(kvid.Version2), "time-field version (1 or 2)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 3 {
		return errors.New("usage: kvid encode [-version 1|2] <time> <sequence> <node>")
	}
	values := make([]uint64, 3)
	for i, arg := range fs.Args() {
		value, err := strconv.ParseUint(arg, 10, 64)
		if err != nil {
			return fmt.Errorf("invalid field %d: %w", i+1, err)
		}
		values[i] = value
	}
	if values[1] > 0xffff || values[2] > 0xffff {
		return errors.New("sequence and node must fit in 16 bits")
	}
	id := kvid.ID{
		Time:     values[0],
		Sequence: uint16(values[1]),
		Node:     uint16(values[2]),
		Version:  kvid.TimeVersion(*version),
	}
	encoded, err := id.Encode()
	if err != nil {
		return err
	}
	fmt.Printf("%x\n", encoded)
	return nil
}

func decode(args []string) error {
	fs := flag.NewFlagSet("decode", flag.ContinueOnError)
	allowLegacy := fs.Bool("legacy", false, "accept a legacy byte-order group")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: kvid decode [-legacy] <hex-record>")
	}
	record, err := parseRecord(fs.Arg(0))
	if err != nil {
		return err
	}
	var id kvid.ID
	if *allowLegacy {
		id, err = kvid.DecodeLegacy(record)
	} else {
		id, err = kvid.Decode(record)
	}
	if err != nil {
		return err
	}
	canonical := append([]byte(nil), record...)
	if err := kvid.Canonicalize(canonical, canonical); err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(struct {
		Time      uint64 `json:"time"`
		Sequence  uint16 `json:"sequence"`
		Node      uint16 `json:"node"`
		Version   uint8  `json:"version"`
		Canonical string `json:"canonical"`
	}{
		Time:      id.Time,
		Sequence:  id.Sequence,
		Node:      id.Node,
		Version:   uint8(id.Version),
		Canonical: hex.EncodeToString(canonical),
	})
}

func parseRecord(value string) ([]byte, error) {
	record, err := hex.DecodeString(strings.TrimSpace(value))
	if err != nil {
		return nil, fmt.Errorf("invalid hex: %w", err)
	}
	if len(record) != kvid.Size {
		return nil, fmt.Errorf("%w: got %d bytes, want %d", kvid.ErrSize, len(record), kvid.Size)
	}
	return record, nil
}
