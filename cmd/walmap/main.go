package main

import (
	"fmt"
	"os"
)

const usage = `walmap - layered WAL corruption map and partial recovery

Usage:
  walmap generate [flags]
  walmap map      [flags]
  walmap recover  [flags]
  walmap bench    [flags]

Run "walmap <command> -h" for command-specific flags.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	commands := map[string]func([]string) error{
		"generate": runGenerate,
		"map":      runMap,
		"recover":  runRecover,
		"bench":    runBench,
	}
	run, ok := commands[os.Args[1]]
	if !ok {
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", os.Args[1], usage)
		os.Exit(2)
	}
	if err := run(os.Args[2:]); err != nil {
		fmt.Fprintf(os.Stderr, "walmap: %v\n", err)
		os.Exit(1)
	}
}
