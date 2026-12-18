package main

import (
	"os"
	"runtime/debug"

	"github.com/LynnfiniteOrg/doppel/internal/cli"
)

func main() {
	if cli.Version == "dev" {
		if info, ok := debug.ReadBuildInfo(); ok && info.Main.Sum != "" {
			cli.Version = info.Main.Version
		}
	}
	os.Exit(cli.Main(os.Args[1:], os.Stdout, os.Stderr))
}
