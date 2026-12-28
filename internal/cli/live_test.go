package cli_test

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/iuriaranda/fluxplan/internal/cli"
	"github.com/stretchr/testify/require"
)

func TestOfflineModeSelection(t *testing.T) {
	for _, tt := range []struct {
		name                    string
		args, env               []string
		status, reason, overall string
		code                    int
	}{
		{"default", nil, nil, "offline", "no kubeconfig configured", "ok", 0},
		{"explicit offline", []string{"--mode", "offline"}, []string{"FLUXPLAN_MODE=live", "FLUXPLAN_KUBECONFIG=/missing"}, "offline", "offline mode selected", "ok", 0},
		{"live missing config", nil, []string{"FLUXPLAN_MODE=live"}, "failed", "no kubeconfig configured", "failed", 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			fake := newFakeFlate(t, "", "", 0)
			var stdout, stderr bytes.Buffer
			args := append([]string{"--path", t.TempDir(), "--output-dir", dir, "--flate", fake.path}, tt.args...)
			require.Equal(t, tt.code, cli.Run(args, tt.env, &stdout, &stderr))
			if tt.name == "explicit offline" {
				require.Contains(t, stdout.String(), "### Capacity\n\nSkipped: offline mode selected")
			}
			require.JSONEq(t, `{"status":"`+tt.overall+`","base":"","changes":[],"suppressed":[],"validation":{"checked":0,"skipped":0,"invalid":0},"live":{"status":"`+tt.status+`","reason":"`+tt.reason+`"}}`, readFile(t, filepath.Join(dir, "changes.json")))
		})
	}
}

func TestModeUsage(t *testing.T) {
	for _, env := range [][]string{nil, {"FLUXPLAN_MODE=unknown"}} {
		var stdout, stderr bytes.Buffer
		args := []string{"--output-dir", t.TempDir()}
		if env == nil {
			args = append(args, "--mode=")
		}
		require.Equal(t, 2, cli.Run(args, env, &stdout, &stderr))
		require.Equal(t, "fluxplan: mode must be auto, live or offline\n", stderr.String())
	}
}

func TestKubeconfigOutsideRenderedPath(t *testing.T) {
	path := t.TempDir()
	contained := filepath.Join(path, "config")
	require.NoError(t, os.WriteFile(contained, []byte("invalid"), 0o600))
	external := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(contained, external))
	for _, config := range []string{contained, external, filepath.Join(path, "missing")} {
		var stdout, stderr bytes.Buffer
		args := []string{"--path", path, "--kubeconfig", config, "--flate", filepath.Join(t.TempDir(), "unused")}
		require.Equal(t, 2, cli.Run(args, nil, &stdout, &stderr))
		require.Equal(t, "fluxplan: the kubeconfig must be outside the rendered path\n", stderr.String())
	}
}

func TestFallbackFailureCommentBudget(t *testing.T) {
	const budget = 160
	fake := newFakeFlate(t, "render failed", "", 1)
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	args := []string{"--mode", "auto", "--path", t.TempDir(), "--flate", fake.path, "--output-dir", dir, "--kubeconfig", filepath.Join(t.TempDir(), "missing"), "--max-comment-bytes", "160"}
	require.Equal(t, 1, cli.Run(args, nil, &stdout, &stderr))
	const warning = "⚠️ **Live check skipped:** no usable kubeconfig. This report is offline only.\n\n"
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	full := readFile(t, filepath.Join(dir, "report-full.md"))
	for _, report := range []string{comment, full} {
		require.True(t, strings.HasPrefix(report, warning+"## ❌ Render check failed"))
	}
	require.LessOrEqual(t, len(comment), budget)
	require.Contains(t, full, "render failed")
}

func liveConfig(t *testing.T, server, auth string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "config")
	data := fmt.Sprintf(`apiVersion: v1
kind: Config
current-context: test
contexts:
- name: test
  context: {cluster: test, user: test}
clusters:
- name: test
  cluster: {server: %q}
users:
- name: test
  user: {%s}
`, server, auth)
	require.NoError(t, os.WriteFile(file, []byte(data), 0o600))
	return file
}

func TestLiveModeDecisions(t *testing.T) {
	for _, tt := range []struct {
		name, mode                          string
		version, list                       int
		wantStatus, wantReason, wantOverall string
		wantProbes                          int
	}{
		{"offline", "offline", 200, 200, "offline", "offline mode selected", "ok", 0},
		{"auto success", "auto", 200, 200, "ok", "the cluster answered a read-only probe", "ok", 2},
		{"live success", "live", 200, 200, "ok", "the cluster answered a read-only probe", "ok", 2},
		{"unreachable", "auto", 503, 200, "fallback", "the server answered HTTP 503", "ok", 1},
		{"401 version", "live", 401, 200, "failed", "the cluster refused the live read (HTTP 401)", "partial", 1},
		{"403 list", "auto", 200, 403, "failed", "the cluster refused the live read (HTTP 403)", "partial", 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var probes atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" && (r.URL.Path == "/api/v1/nodes" || r.URL.Path == "/api/v1/pods") {
					_, _ = io.WriteString(w, `{"items":[]}`)
					return
				}
				step := probes.Add(1)
				if step == 1 && r.Method == "GET" && r.URL.RequestURI() == "/version" {
					w.WriteHeader(tt.version)
					_, _ = io.WriteString(w, `{"gitVersion":"v1.29.4"}`)
				} else if step == 2 && r.Method == "GET" && r.URL.RequestURI() == "/api/v1/namespaces?limit=1" {
					w.WriteHeader(tt.list)
					_, _ = io.WriteString(w, "{}")
				} else {
					t.Error("unexpected probe request")
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			t.Cleanup(server.Close)
			host := server.URL
			fake := newFakeFlate(t, "", "", 0)
			dir := t.TempDir()
			output := filepath.Join(dir, "step-output")
			require.NoError(t, os.WriteFile(output, []byte("previous=value\n"), 0o600))
			config := liveConfig(t, host, "")
			var stdout, stderr bytes.Buffer
			args := []string{"--path", t.TempDir(), "--flate", fake.path, "--output-dir", dir, "--mode", tt.mode, "--rbac-hint", "Ask the\ncluster\x00 administrator"}
			env := []string{"FLUXPLAN_MODE=invalid", "KUBECONFIG=" + config + string(os.PathListSeparator) + "/missing", "GITHUB_OUTPUT=" + output}
			require.Zero(t, cli.Run(args, env, &stdout, &stderr))
			wantDiff := ""
			if tt.wantStatus == "ok" {
				wantDiff = `,"capacity":{"verdict":"fit","requests":{"cpu":"0","memory":"0"},"allocatable":{"cpu":"0","memory":"0"},"change":{"cpu":"0","memory":"0"}},"liveDiff":{"compared":0,"unchanged":0,"omittedRbac":0,"omittedPolicy":0,"notApplied":0,"deletedRbac":0,"deletedPolicy":0,"inventoryUnreadable":0,"deletionsFromInventories":false,"noFluxOwner":true}`
			}
			require.JSONEq(t, fmt.Sprintf(`{"status":%q,"base":"","changes":[],"suppressed":[],"validation":{"checked":0,"skipped":0,"invalid":0},"live":{"status":%q,"reason":%q}%s}`, tt.wantOverall, tt.wantStatus, tt.wantReason, wantDiff), readFile(t, filepath.Join(dir, "changes.json")))
			require.EqualValues(t, tt.wantProbes, probes.Load())
			require.Equal(t, "previous=value\nlive-status="+tt.wantStatus+"\nlive-status-reason="+tt.wantReason+"\n", readFile(t, output))
			switch tt.wantStatus {
			case "ok":
				require.Contains(t, stdout.String(), "### Cluster\n\nConnected to the cluster at `"+host+"` (Kubernetes v1.29.4) with read-only access.")
				require.NotContains(t, stdout.String(), "### Live checks")
				require.Less(t, strings.Index(stdout.String(), "### Cluster"), strings.Index(stdout.String(), "### Rendered diff"))
			case "failed":
				require.Contains(t, stdout.String(), "### Cluster\n\nThe live sections failed: "+tt.wantReason+". Ask the cluster  administrator")
				require.NotContains(t, stdout.String(), "Live check skipped")
				require.NotContains(t, stdout.String(), "### Live checks")
			case "fallback":
				require.True(t, strings.HasPrefix(stdout.String(), "⚠️ **Live check skipped:** could not reach the cluster at `"+host+"`."))
				require.Contains(t, stdout.String(), "### Cluster\n\nSkipped: could not reach the cluster ("+tt.wantReason+")")
				require.NotContains(t, stdout.String(), "### Live checks")
			}
		})
	}
}

func TestLiveKubeconfigCanaries(t *testing.T) {
	const pw, token, cert = "CANARYPW", "CANARYTOKEN", "CANARYCERT"
	host := "https://127.0.0.1:12345"
	encoded := base64.StdEncoding.EncodeToString([]byte(cert))
	// The invalid, paired certificate and key force transport setup to fail before dialing.
	config := liveConfig(t, "https://user:"+pw+"@127.0.0.1:12345/prefix?opaque=hidden", "token: "+token+", client-certificate-data: "+encoded+", client-key-data: "+encoded)
	fake := newFakeFlate(t, "", "", 0)
	dir := t.TempDir()
	output := filepath.Join(dir, "step-output")
	var stdout, stderr bytes.Buffer
	args := []string{"--path", t.TempDir(), "--flate", fake.path, "--output-dir", dir, "--kubeconfig", config}
	require.Zero(t, cli.Run(args, []string{"GITHUB_OUTPUT=" + output}, &stdout, &stderr))
	require.True(t, strings.Contains(stdout.String(), "at `"+host+"`."), "fallback must display the sanitized cluster host")
	for _, content := range []string{stdout.String(), stderr.String(), readFile(t, filepath.Join(dir, "comment.md")), readFile(t, filepath.Join(dir, "report-full.md")), readFile(t, filepath.Join(dir, "changes.json")), readFile(t, output)} {
		for _, canary := range []string{pw, token, cert, encoded, "user:", "opaque="} {
			require.False(t, strings.Contains(content, canary), "an output contained kubeconfig or hint data")
		}
	}
}

func TestCapacityReadRefused(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/version":
			_, _ = io.WriteString(w, `{"gitVersion":"v1.35.0"}`)
		case "/api/v1/namespaces":
			_, _ = io.WriteString(w, "{}")
		case "/api/v1/nodes":
			http.Error(w, "private server message", http.StatusForbidden)
		default:
			t.Errorf("unexpected read %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := cli.Run([]string{"--mode", "live", "--kubeconfig", liveConfig(t, server.URL, ""), "--path", t.TempDir(), "--output-dir", dir, "--flate", newFakeFlate(t, "", "", 0).path, "--rbac-hint", "Ask for node list access"}, nil, &stdout, &stderr)
	require.Zero(t, code, stderr.String())
	require.Contains(t, stdout.String(), "HTTP 403")
	require.Contains(t, stdout.String(), "Ask for node list access")
	require.NotContains(t, stdout.String(), "private server message")
	require.Contains(t, readFile(t, filepath.Join(dir, "changes.json")), `"status":"partial"`)
}
