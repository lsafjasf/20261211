package main

import (
	"fmt"
	"strconv"
	"strings"
)

type uintList []uint64

func (u *uintList) String() string {
	parts := make([]string, len(*u))
	for i, value := range *u {
		parts[i] = strconv.FormatUint(value, 10)
	}
	return strings.Join(parts, ",")
}

func (u *uintList) Set(value string) error {
	if value == "" {
		return nil
	}
	for _, part := range strings.Split(value, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		id, err := strconv.ParseUint(part, 10, 64)
		if err != nil {
			return fmt.Errorf("invalid id %q: %w", part, err)
		}
		*u = append(*u, id)
	}
	return nil
}
