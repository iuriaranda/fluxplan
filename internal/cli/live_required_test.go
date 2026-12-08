package cli_test

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/iuriaranda/fluxplan/internal/cli"
	"github.com/stretchr/testify/require"
)

const liveRequiredMessage = "The live check failed:"

func TestExplicitLiveModeFails(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, "unavailable")
	}))
	server.Close() // closed port: the cluster is unreachable
	unavailable := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(unavailable.Close)

	for _, tt := range []struct {
		name, config string
	}{
		{"missing kubeconfig", ""},
		{"unusable kubeconfig", filepath.Join(t.TempDir(), "not-a-kubeconfig")},
		{"unreachable cluster", liveConfig(t, server.URL, "")},
		{"cluster answers HTTP 503", liveConfig(t, unavailable.URL, "")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.name == "unusable kubeconfig" {
				require.NoError(t, os.WriteFile(tt.config, []byte("apiVersion: ["), 0o600))
			}
			fake := newFakeFlate(t, "", "", 0)
			dir := t.TempDir()
			output := filepath.Join(dir, "step-output")
			var stdout, stderr bytes.Buffer
			args := []string{"--mode", "live", "--path", t.TempDir(), "--flate", fake.path, "--output-dir", dir}
			env := []string{"GITHUB_OUTPUT=" + output}
			if tt.config != "" {
				args = append(args, "--kubeconfig", tt.config)
			} else {
				env = append(env, "HOME="+t.TempDir())
			}
			require.Equal(t, 1, cli.Run(args, env, &stdout, &stderr), "an explicit --mode live must fail the run")
			require.Contains(t, readFile(t, output), "live-status=failed\n")
			require.NotContains(t, readFile(t, output), "live-status=fallback")
			changes := readFile(t, filepath.Join(dir, "changes.json"))
			require.Contains(t, changes, `"live":{"status":"failed"`)
			require.Contains(t, changes, `"status":"failed"`)
			for _, report := range []string{stdout.String(), readFile(t, filepath.Join(dir, "comment.md")), readFile(t, filepath.Join(dir, "report-full.md"))} {
				require.True(t, strings.HasPrefix(report, "❌ **"+liveRequiredMessage), "fixed failure message must come first:\n"+report)
				require.NotContains(t, report, "Live check skipped")
			}
		})
	}
}

func TestAutoModeStillFallsBack(t *testing.T) {
	fake := newFakeFlate(t, "", "", 0)
	dir := t.TempDir()
	output := filepath.Join(dir, "step-output")
	var stdout, stderr bytes.Buffer
	args := []string{"--mode", "auto", "--path", t.TempDir(), "--flate", fake.path, "--output-dir", dir, "--kubeconfig", filepath.Join(t.TempDir(), "missing")}
	require.Zero(t, cli.Run(args, []string{"GITHUB_OUTPUT=" + output}, &stdout, &stderr))
	require.Contains(t, readFile(t, output), "live-status=fallback\n")
	require.NotContains(t, stdout.String(), liveRequiredMessage)
}
