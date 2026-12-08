// Package cli implements the fluxplan command line.
package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
)

// Version is the version reported by the command.
var Version = "dev"

// Run executes fluxplan and returns its exit status.
func Run(args, env []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && args[0] == "version" {
		_, _ = fmt.Fprintln(stdout, Version)
		return 0
	}

	settings := make(map[string]string, len(env))
	for _, entry := range env {
		key, value, ok := strings.Cut(entry, "=")
		if ok {
			settings[key] = value
		}
	}

	flags := flag.NewFlagSet("fluxplan", flag.ContinueOnError)
	flags.SetOutput(stderr)
	path := flags.String("path", envDefault(settings, "FLUXPLAN_PATH", "."), "GitOps directory to render")
	outputDir := flags.String("output-dir", envDefault(settings, "FLUXPLAN_OUTPUT_DIR", "."), "directory for report files")
	flate := flags.String("flate", envDefault(settings, "FLUXPLAN_FLATE", "flate"), "flate executable")
	restrictEgress := flags.Bool("restrict-egress", settings["GITHUB_ACTIONS"] == "true", "restrict renderer network egress")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 {
		_, _ = fmt.Fprintf(stderr, "fluxplan: unexpected argument %q\n", flags.Arg(0))
		return 2
	}

	egressFlagSet := false
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "restrict-egress" {
			egressFlagSet = true
		}
	})
	if !egressFlagSet {
		if value, ok := settings["FLUXPLAN_RESTRICT_EGRESS"]; ok {
			var err error
			*restrictEgress, err = strconv.ParseBool(value)
			if err != nil {
				_, _ = fmt.Fprintln(stderr, "fluxplan: FLUXPLAN_RESTRICT_EGRESS must be a boolean")
				return 2
			}
		}
	}

	output, err := runFlate(*flate, *path, *restrictEgress, env)
	var exitErr *exec.ExitError
	failed := errors.As(err, &exitErr)
	if err != nil && !failed {
		_, _ = fmt.Fprintf(stderr, "fluxplan: start flate: %v\n", err)
		return 2
	}
	if err := writeReports(*outputDir, string(output), failed); err != nil {
		_, _ = fmt.Fprintf(stderr, "fluxplan: write reports: %v\n", err)
		return 2
	}
	if failed {
		return 1
	}
	return 0
}

func envDefault(env map[string]string, key, fallback string) string {
	if value, ok := env[key]; ok {
		return value
	}
	return fallback
}
