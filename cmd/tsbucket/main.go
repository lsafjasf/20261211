package main

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"tsbucket"
)

const usage = `Usage:
  tsbucket encode [flags]
  tsbucket decode [flags]
  tsbucket validate [flags]
  tsbucket acceptance [flags]

Encode text timestamps (one integer per token/line) into a TSB1 block.
Decode a TSB1 block and print one int64 timestamp per line.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		fmt.Fprintln(os.Stderr, "tsbucket: missing command")
		os.Exit(2)
	}
	cmd := os.Args[1]
	args := os.Args[2:]
	var err error
	switch cmd {
	case "encode":
		err = runEncode(args)
	case "decode":
		err = runDecode(args)
	case "validate":
		err = runValidate(args)
	case "acceptance":
		err = runAcceptance(args)
	default:
		fmt.Fprint(os.Stderr, usage)
		err = fmt.Errorf("unknown command %q", cmd)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "tsbucket:", err)
		os.Exit(1)
	}
}

func readInput(path string) ([]byte, error) {
	if path == "" {
		return io.ReadAll(os.Stdin)
	}
	return os.ReadFile(path)
}

func writeOutput(path string, data []byte) error {
	if path == "" {
		_, err := os.Stdout.Write(data)
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// parseBucketWidth accepts either a plain nanosecond integer or a Go duration
// string such as "1m" or "500ms".
func parseBucketWidth(s string) (int64, error) {
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		if n < tsbucket.MinBucketWidth || n > tsbucket.MaxBucketWidth {
			return 0, fmt.Errorf("bucket width %d is outside [1, 1<<62] nanoseconds", n)
		}
		return n, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("invalid bucket width %q: use nanosecond integer or Go duration: %w", s, err)
	}
	n := int64(d)
	if n < tsbucket.MinBucketWidth || n > tsbucket.MaxBucketWidth {
		return 0, fmt.Errorf("bucket width %d is outside [1, 1<<62] nanoseconds", n)
	}
	return n, nil
}

// parseTimestampText splits on any whitespace and parses decimal int64 values,
// matching the one-integer-per-token input contract.
func parseTimestampText(data []byte) ([]int64, error) {
	tokens := strings.Fields(string(data))
	values := make([]int64, 0, len(tokens))
	for i, tok := range tokens {
		v, err := strconv.ParseInt(tok, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("timestamp token %d %q is not int64 nanoseconds: %w",
				i, tok, err)
		}
		values = append(values, v)
	}
	return values, nil
}
