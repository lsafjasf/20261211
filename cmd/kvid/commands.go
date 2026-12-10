package main

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/lsafjasf/20261211"
)

func check(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: kvid check <hex-record>")
	}
	record, err := parseRecord(args[0])
	if err != nil {
		return err
	}
	if _, err := kvid.Decode(record); err != nil {
		return err
	}
	fmt.Println("ok")
	return nil
}

func migrate(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: kvid migrate <hex-records>")
	}
	records, err := hex.DecodeString(strings.TrimSpace(args[0]))
	if err != nil {
		return fmt.Errorf("invalid hex: %w", err)
	}
	if len(records) == 0 || len(records)%kvid.Size != 0 {
		return fmt.Errorf("%w: got %d bytes", kvid.ErrSize, len(records))
	}
	count, err := kvid.CanonicalizeInPlace(records)
	if err != nil {
		return fmt.Errorf("record %d: %w", count, err)
	}
	fmt.Printf("%x\n", records)
	return nil
}
