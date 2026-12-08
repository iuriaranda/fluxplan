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
	base := flags.String("base", settings["FLUXPLAN_BASE"], "Git revision for the offline diff")
	path := flags.String("path", envDefault(settings, "FLUXPLAN_PATH", "."), "GitOps directory to render")
	outputDir := flags.String("output-dir", envDefault(settings, "FLUXPLAN_OUTPUT_DIR", "."), "directory for report files")
	flate := flags.String("flate", envDefault(settings, "FLUXPLAN_FLATE", "flate"), "flate executable")
	format := envDefault(settings, "FLUXPLAN_OUTPUT", "markdown")
	flags.StringVar(&format, "output", format, "stdout format: markdown or json")
	flags.StringVar(&format, "o", format, "shorthand for --output")
	full := flags.Bool("full", false, "print the full report")
	restrictEgress := flags.Bool("restrict-egress", settings["GITHUB_ACTIONS"] == "true", "restrict renderer network egress")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 {
		_, _ = fmt.Fprintf(stderr, "fluxplan: unexpected argument %q\n", flags.Arg(0))
		return 2
	}

	if format != "markdown" && format != "json" {
		_, _ = fmt.Fprintln(stderr, "fluxplan: output must be markdown or json")
		return 2
	}
	explicit := make(map[string]bool)
	flags.Visit(func(f *flag.Flag) { explicit[f.Name] = true })
	for _, setting := range []struct {
		flag, key string
		value     *bool
	}{
		{"restrict-egress", "FLUXPLAN_RESTRICT_EGRESS", restrictEgress},
		{"full", "FLUXPLAN_FULL", full},
	} {
		if value, ok := settings[setting.key]; ok && !explicit[setting.flag] {
			parsed, err := strconv.ParseBool(value)
			if err != nil {
				_, _ = fmt.Fprintf(stderr, "fluxplan: %s must be a boolean\n", setting.key)
				return 2
			}
			*setting.value = parsed
		}
	}

	result := report{Status: "ok", Base: *base, Changes: []change{}, Suppressed: []withheld{}}
	comment, err := checkRender(*flate, *path, *restrictEgress, env, stderr, &result)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "fluxplan: start flate: %v\n", err)
		return 2
	}
	files, err := writeReports(*outputDir, comment, result)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "fluxplan: write reports: %v\n", err)
		return 2
	}
	selected := files.comment
	switch {
	case format == "json":
		selected = files.changes
	case *full:
		selected = files.full
	}
	if _, err := stdout.Write(selected); err != nil {
		_, _ = fmt.Fprintf(stderr, "fluxplan: print report: %v\n", err)
		return 2
	}
	if result.Status == "failed" {
		return 1
	}
	return 0
}

func checkRender(binary, path string, restrictEgress bool, env []string, stderr io.Writer, result *report) (string, error) {
	output, err := flateCommand(binary, env, restrictEgress, "test", "-p", path).CombinedOutput()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		result.Status = "failed"
		return failureReport("flate test", exitErr.ExitCode(), string(output)), nil
	}
	if err != nil {
		return "", err
	}
	if result.Base != "" {
		raw, diagnostics, err := runDiff(binary, path, result.Base, restrictEgress, env)
		if errors.As(err, &exitErr) {
			result.Status = "failed"
			return failureReport("flate diff", exitErr.ExitCode(), diagnostics), nil
		}
		if err != nil {
			return "", err
		}
		if err := readDiff(raw, result); err != nil {
			_, _ = fmt.Fprintf(stderr, "fluxplan: read diff: %v\n", err)
			result.Status = "failed"
			result.Changes = []change{}
			result.Suppressed = []withheld{}
			return fmt.Sprintf("## ❌ Render check failed\n\nThe diff output could not be read: %s.\n", diffReadReason(err)), nil
		}
	}
	return renderReport(*result), nil
}

func envDefault(env map[string]string, key, fallback string) string {
	if value, ok := env[key]; ok {
		return value
	}
	return fallback
}

func diffReadReason(err error) string {
	var readErr *diffReadError
	if errors.As(err, &readErr) {
		return readErr.Reason
	}
	return reasonInvalid
}
