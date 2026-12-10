package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "generate":
		err = runGenerate(os.Args[2:])
	case "open":
		err = runOpen(os.Args[2:])
	case "verify":
		err = runVerify(os.Args[2:])
	case "bench":
		err = runBench(os.Args[2:])
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "tailfile:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage:
  tailfile generate --path FILE --records N --payload BYTES [--seed N]
  tailfile open --path FILE [--cache-mb N]
  tailfile verify --path FILE [--cache-mb N]
  tailfile bench [--dir DIR] [--open-size-mb N] [--corpus-size-mb N] [--cache-mb N]`)
}
