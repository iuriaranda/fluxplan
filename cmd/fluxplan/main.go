// Command fluxplan validates Flux GitOps changes and writes a report.
package main

import (
	"os"

	"github.com/iuriaranda/fluxplan/internal/cli"
)

var version = "dev"

func main() {
	cli.Version = version
	os.Exit(cli.Run(os.Args[1:], os.Environ(), os.Stdout, os.Stderr))
}
