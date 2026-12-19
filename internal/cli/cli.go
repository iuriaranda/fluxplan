// Package cli implements the fluxplan command line.
package cli

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

// Version is the version reported by the command.
var Version = "dev"

var kubernetesVersionPattern = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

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

	validation := validationOptions{}
	var flagOutput bytes.Buffer
	flags := flag.NewFlagSet("fluxplan", flag.ContinueOnError)
	flags.SetOutput(&flagOutput)
	mode := flags.String("mode", "auto", "cluster access mode: auto, live or offline")
	kubeconfig := flags.String("kubeconfig", "", "kubeconfig outside the rendered tree")
	rbacHint := flags.String("rbac-hint", "", "advice to show if the cluster denies the live read")
	base := flags.String("base", settings["FLUXPLAN_BASE"], "Git revision for the offline diff")
	path := flags.String("path", envDefault(settings, "FLUXPLAN_PATH", "."), "GitOps directory to render")
	outputDir := flags.String("output-dir", envDefault(settings, "FLUXPLAN_OUTPUT_DIR", "."), "directory for report files")
	flate := flags.String("flate", envDefault(settings, "FLUXPLAN_FLATE", "flate"), "flate executable")
	format := envDefault(settings, "FLUXPLAN_OUTPUT", "markdown")
	flags.StringVar(&format, "output", format, "stdout format: markdown or json")
	flags.StringVar(&format, "o", format, "shorthand for --output")
	maxCommentBytes := flags.Int("max-comment-bytes", defaultCommentBytes, "maximum comment size in UTF-8 bytes")
	reportURL := flags.String("report-url", settings["FLUXPLAN_REPORT_URL"], "URL of the full report artifact")
	full := flags.Bool("full", false, "print the full report")
	restrictEgress := flags.Bool("restrict-egress", settings["GITHUB_ACTIONS"] == "true", "restrict flate network egress only; schema downloads are not affected")
	flags.StringVar(&validation.version, "kubernetes-version", envDefault(settings, "FLUXPLAN_KUBERNETES_VERSION", defaultKubernetesVersion), "Kubernetes schema version")
	flags.Func("schema-location", "kubeconform schema location (repeatable)", func(location string) error {
		validation.locations = append(validation.locations, location)
		return nil
	})
	parseErr := flags.Parse(args)
	if parseErr != nil {
		_, _ = flagOutput.WriteTo(stderr)
		return 2
	}
	if flags.NArg() != 0 {
		_, _ = fmt.Fprintf(stderr, "fluxplan: unexpected argument %q\n", flags.Arg(0))
		return 2
	}

	if !kubernetesVersionPattern.MatchString(validation.version) {
		_, _ = fmt.Fprintln(stderr, "fluxplan: kubernetes version must use MAJOR.MINOR.PATCH")
		return 2
	}
	if format != "markdown" && format != "json" {
		_, _ = fmt.Fprintln(stderr, "fluxplan: output must be markdown or json")
		return 2
	}
	explicit := make(map[string]bool)
	flags.Visit(func(f *flag.Flag) { explicit[f.Name] = true })
	if !explicit["mode"] {
		*mode = envDefault(settings, "FLUXPLAN_MODE", "auto")
	}
	if *mode != "auto" && *mode != "live" && *mode != "offline" {
		_, _ = fmt.Fprintln(stderr, "fluxplan: mode must be auto, live or offline")
		return 2
	}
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

	if value, ok := settings["FLUXPLAN_MAX_COMMENT_BYTES"]; ok && !explicit["max-comment-bytes"] {
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed <= 0 {
			_, _ = fmt.Fprintln(stderr, "fluxplan: FLUXPLAN_MAX_COMMENT_BYTES must be a positive integer")
			return 2
		}
		*maxCommentBytes = parsed
	}
	if *maxCommentBytes <= 0 {
		_, _ = fmt.Fprintln(stderr, "fluxplan: --max-comment-bytes must be a positive integer")
		return 2
	}

	configPath := kubeconfigPath(*kubeconfig, explicit["kubeconfig"], settings)
	if configPath != "" {
		configPath = resolvedPath(configPath)
		if kubeconfigInside(configPath, *path) {
			_, _ = fmt.Fprintln(stderr, "fluxplan: the kubeconfig must be outside the rendered path")
			return 2
		}
	}

	if !explicit["rbac-hint"] {
		*rbacHint = settings["FLUXPLAN_RBAC_HINT"]
	}
	if locations := settings["FLUXPLAN_SCHEMA_LOCATIONS"]; len(validation.locations) == 0 && locations != "" {
		for location := range strings.SplitSeq(locations, "\n") {
			if location = strings.TrimSpace(location); location != "" {
				validation.locations = append(validation.locations, location)
			}
		}
	}
	rendered, finish := startRenderRun()
	defer finish()
	live := selectLive(*mode, configPath, clipBytes(singleLine(*rbacHint), 500))
	result := report{Status: "ok", Live: live, Base: *base, Changes: []change{}, Suppressed: []withheld{}}
	switch {
	case live.required:
		result.Status = "failed"
	case live.Status == liveFailed:
		result.Status = "partial"
	}
	warning := live.warning() + live.requiredFailure()
	limits := commentLimits{bytes: max(0, *maxCommentBytes-len(warning)), reportURL: *reportURL}
	comment, fullReport, err := checkRender(*flate, *path, *restrictEgress, env, stderr, &result, limits, validation)
	rendered()
	writeLiveOutputs(settings["GITHUB_OUTPUT"], result.Live, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "fluxplan: start flate: %v\n", err)
		return 2
	}
	comment, fullReport = liveReports(comment, fullReport, result, warning, limits)
	files, err := writeReports(*outputDir, comment, fullReport, result)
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

func checkRender(binary, path string, restrictEgress bool, env []string, stderr io.Writer, result *report, limits commentLimits, validation validationOptions) (string, string, error) {
	supply := placeholderSupply{checkoutPath: path}
	defer supply.cleanup()
	output, err := supply.test(binary, path, restrictEgress, env, result)
	var supplyErr *placeholderError
	if errors.As(err, &supplyErr) {
		return placeholderFailure(result, supplyErr)
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		result.Status = "failed"
		posted, full := failureReport("flate test", exitErr.ExitCode(), string(output), limits)
		return posted, full, nil
	}
	if err != nil {
		return "", "", err
	}
	var basePath string
	var baseErr error
	if result.Base != "" {
		var cleanup func()
		basePath, cleanup, baseErr = extractSecretBase(path, result.Base, env)
		if baseErr == nil {
			defer cleanup()
			_, err := supply.test(binary, basePath, restrictEgress, env, result)
			if errors.As(err, &supplyErr) {
				return placeholderFailure(result, supplyErr)
			}
		}
	}
	if result.Live.crds != nil {
		validation.openAPI = result.Live.openAPI
		validation.clusterSchemas = clusterSchemaLoader(result.Live.crds, renderCRDs(binary, path, restrictEgress, env, supply.files))
	}
	checked, diagnostics, err := runValidationBuild(binary, path, restrictEgress, env, supply.files, validation)
	if errors.As(err, &exitErr) {
		result.Status = "failed"
		posted, full := failureReport("flate build", exitErr.ExitCode(), diagnostics, limits)
		return posted, full, nil
	}
	if err != nil {
		return "", "", err
	}
	result.Validation = checked
	if checked.ClusterSchemas != nil && checked.ClusterSchemas.refused {
		// A refused list is a configuration problem, like a refused probe: it
		// changes the live status and shows the RBAC hint.
		result.Live.Status, result.Live.Reason = liveFailed, checked.ClusterSchemas.Unavailable
		if result.Status == "ok" {
			result.Status = "partial"
		}
	}
	if checked.Invalid > 0 || checked.Reason != "" {
		result.Status = "failed"
	}
	api := result.Live.client
	if result.Base != "" {
		raw, diagnostics, err := runDiff(binary, path, result.Base, restrictEgress, env, supply.files)
		if errors.As(err, &exitErr) {
			result.Status = "failed"
			var notices []string
			if baseErr != nil {
				// The base lookup is skipped, so flate may miss inputs that only the base needs.
				notices = append(notices, skippedBaseLookupNotice)
			}
			posted, full := failureReport("flate diff", exitErr.ExitCode(), diagnostics, limits, notices...)
			return posted, full, nil
		}
		if err != nil {
			return "", "", err
		}
		if err := readDiff(raw, result); err != nil {
			_, _ = fmt.Fprintf(stderr, "fluxplan: read diff: %v\n", err)
			result.Status = "failed"
			result.Changes = []change{}
			result.Suppressed = []withheld{}
			failure := fmt.Sprintf("## ❌ Render check failed\n\nThe diff output could not be read: %s.\n", diffReadReason(err))
			return failure, failure, nil
		}
		if api != nil {
			applyLiveDiff(api, binary, path, restrictEgress, env, supply.files, result, true)
		}
		checkRollout(binary, path, restrictEgress, env, supply.files, result)
		var rows []change
		if result.LiveDiff == nil || !result.LiveDiff.DeletionsFromInventories {
			rows, err = renderSecretChanges(binary, path, basePath, baseErr, restrictEgress, env, supply.files)
		}
		if err != nil {
			if result.Status == "ok" {
				result.Status = "partial"
			}
			result.SecretWarning = "Secrets could not be listed: " + err.Error() + "."
		} else {
			result.Changes = append(result.Changes, rows...)
			sortChanges(result)
		}
	}
	if result.Base == "" && api != nil {
		applyLiveDiff(api, binary, path, restrictEgress, env, supply.files, result, false)
		checkRollout(binary, path, restrictEgress, env, supply.files, result)
	}
	checkCapacity(result)
	posted, full := renderReport(*result, limits)
	result.liveSectionWritten = true
	return posted, full, nil
}

const skippedBaseLookupNotice = "⚠️ The base copy could not be made, so fluxplan did not look for placeholder inputs on the base revision."

func placeholderFailure(result *report, err *placeholderError) (string, string, error) {
	result.Status = "failed"
	failure := "## ❌ Render check failed\n\n" + err.Error() + "\n"
	return failure, failure, nil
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
