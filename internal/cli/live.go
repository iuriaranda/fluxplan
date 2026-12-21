package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/iuriaranda/fluxplan/internal/cluster"
)

const (
	liveOffline  = "offline"
	liveFallback = "fallback"
	liveOK       = "ok"
	liveFailed   = "failed"
)

type liveCheck struct {
	Status  string `json:"status"`
	Reason  string `json:"reason"`
	host    string
	version string
	hint    string
	// crds reads the cluster's CRDs. It is set only when the probe succeeded.
	crds    crdLister
	openAPI openAPIReader
	// required is set when an explicit --mode live cannot reach the cluster.
	required bool
	// client reads the cluster for the live diff and drain check when the probe succeeded.
	client interface {
		liveAPI
		ZeroDisruptionBudgets(context.Context, string) ([]string, error)
		Capacity(context.Context, cluster.CapacityNeeds) (cluster.CapacitySnapshot, error)
	}
	// diffed is set when the live diff is part of the report.
	diffed bool
}

var liveProbeTimeout = 15 * time.Second

func selectLive(mode, path, hint string) liveCheck {
	if mode == "offline" {
		return liveCheck{Status: liveOffline, Reason: "offline mode selected"}
	}
	if path == "" {
		status := liveOffline
		if mode == "live" {
			status = liveFailed
		}
		return liveCheck{Status: status, Reason: "no kubeconfig configured", required: mode == "live"}
	}

	ctx, cancel := context.WithTimeout(runContext(), liveProbeTimeout)
	defer cancel()
	client, host, err := cluster.NewClient(path, liveProbeTimeout)
	if err != nil {
		live := liveCheck{Status: liveFallback, Reason: err.Error(), host: host}
		if mode == "live" {
			live.Status, live.required = liveFailed, true
		}
		return live
	}
	live := liveProbeReport(client.Probe(ctx), host, hint)
	if live.Status == liveOK {
		live.crds = client
		live.openAPI = client.OpenAPI
		live.hint = hint
		live.client = client
	}
	// An explicit --mode live requires the cluster: a missing, unusable or
	// unreachable kubeconfig fails the run instead of falling back.
	if mode == "live" && live.Status == liveFallback {
		live.Status, live.required = liveFailed, true
	}
	return live
}

func liveProbeReport(result cluster.ProbeResult, host, hint string) liveCheck {
	switch result.Kind {
	case cluster.Reachable:
		return liveCheck{Status: liveOK, Reason: "the cluster answered a read-only probe", host: host, version: result.Version}
	case cluster.Unauthorized, cluster.Forbidden:
		return liveCheck{Status: liveFailed, Reason: result.Reason, hint: hint}
	default:
		return liveCheck{Status: liveFallback, Reason: result.Reason, host: host}
	}
}

func singleLine(text string) string {
	text = ansiEscape.ReplaceAllString(text, "")
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if invisible(r) {
			return ' '
		}
		return r
	}, text))
}

func kubeconfigPath(flagPath string, explicit bool, settings map[string]string) string {
	if !explicit {
		flagPath = settings["FLUXPLAN_KUBECONFIG"]
	}
	if flagPath != "" {
		return flagPath
	}
	if first, _, _ := strings.Cut(settings["KUBECONFIG"], string(os.PathListSeparator)); first != "" {
		return first
	}
	if home := settings["HOME"]; home != "" {
		file := filepath.Join(home, ".kube", "config")
		if _, err := os.Stat(file); err == nil {
			return file
		}
	}
	return ""
}

func resolvedPath(path string) string {
	if absolute, err := filepath.Abs(path); err == nil {
		path = absolute
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}

func kubeconfigInside(config, checkout string) bool {
	rel, err := filepath.Rel(resolvedPath(checkout), config)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// requiredFailure is the fixed banner for a failed explicit --mode live run.
func (live liveCheck) requiredFailure() string {
	if !live.required {
		return ""
	}
	return "❌ **The live check failed:** " + sanitize(live.Reason, false) + ". `--mode live` requires the cluster, so this run failed.\n\n"
}

func (live liveCheck) warning() string {
	if live.Status != liveFallback {
		return ""
	}
	if live.host == "" {
		return "⚠️ **Live check skipped:** no usable kubeconfig. This report is offline only.\n\n"
	}
	return fmt.Sprintf("⚠️ **Live check skipped:** could not reach the cluster at %s. This report is offline only.\n\n", inlineCode(live.host))
}

func (live liveCheck) markdown() string {
	const heading = "\n### Live checks\n\n"
	switch live.Status {
	case liveFallback:
		cause := "could not reach the cluster"
		if live.host == "" {
			cause = "no usable kubeconfig"
		}
		return fmt.Sprintf(heading+"Skipped: %s (%s). The live diff, capacity and live rollout facts are missing.\n", cause, plain(live.Reason))
	case liveOK:
		version := ""
		if live.version != "" {
			version = " (Kubernetes " + plain(live.version) + ")"
		}
		return fmt.Sprintf(heading+"Connected to the cluster at %s%s with read-only access. %s\n", inlineCode(live.host), version, liveScope(live.diffed))
	case liveFailed:
		if live.required {
			return heading + "Failed: " + sanitize(live.Reason, false) + ". `--mode live` requires the cluster, so this run failed.\n"
		}
		text := heading + "The live sections failed: " + sanitize(live.Reason, false) + "."
		if live.hint != "" {
			text += " " + plain(live.hint)
		}
		return text + "\n"
	case liveOffline:
		return heading + "Skipped: offline mode.\n"
	default:
		return heading + "Skipped: offline mode. The live diff, capacity and live rollout facts need cluster access.\n"
	}
}

func liveScope(diffed bool) string {
	if diffed {
		return "The live diff is part of this report. Live rollout facts are not part of this release yet."
	}
	return "The live diff and live rollout facts are not part of this release yet."
}

func writeLiveOutputs(path string, live liveCheck, stderr io.Writer) {
	if path == "" {
		return
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		_, err = fmt.Fprintf(file, "live-status=%s\nlive-status-reason=%s\n",
			singleLine(live.Status), singleLine(live.Reason))
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "fluxplan: warning: could not write live step outputs")
	}
}

func liveReports(comment, full string, result report, warning string, limits commentLimits) (string, string) {
	// A failed render replaces the report, so it has no "Live checks" section yet.
	// Add one unless the report already carries it.
	if result.Status == "failed" && result.Live.Status != liveOffline && !result.liveSectionWritten {
		section := result.Live.markdown()
		full += section
		if len(comment)+len(section) <= limits.bytes {
			comment += section
		}
	}
	if warning != "" && len(comment) > limits.bytes {
		comment = clipMarkdown(comment, limits.bytes)
	}
	return warning + comment, warning + full
}
