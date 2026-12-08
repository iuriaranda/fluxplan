//go:build flate

package offline_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/iuriaranda/fluxplan/internal/cli"
	"github.com/stretchr/testify/require"
)

// TestOfflineRejectsNestedListsKubeconformWouldExpand renders, with real
// flate, a lowercase "kind: list" whose item is a List with an "Items" key.
// kubeconform expands that inner List again, so the leaf's "../" kind must be
// rejected before any schema is loaded from the loopback canary.
func TestOfflineRejectsNestedListsKubeconformWouldExpand(t *testing.T) {
	binary := os.Getenv("FLATE_BIN")
	if binary == "" {
		binary = "flate"
	}
	binary, err := exec.LookPath(binary)
	require.NoError(t, err)
	binary, err = filepath.Abs(binary)
	require.NoError(t, err)

	var hits atomic.Int32
	canary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"type":"object"}`))
	}))
	t.Cleanup(canary.Close)
	root := t.TempDir()
	schemas := filepath.Join(root, "schemas")
	writeJSON := func(path string, doc map[string]any) {
		body, err := json.Marshal(doc)
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, body, 0o644))
	}
	writeJSON(filepath.Join(schemas, "v1.35.0-standalone", "configmap-v1.json"), map[string]any{"type": "object"})
	writeJSON(filepath.Join(root, "outside", "evil-v1.json"), map[string]any{"type": "object", "$ref": canary.URL + "/ssrf-canary"})

	repo, out := t.TempDir(), t.TempDir()
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}
	cmd := exec.CommandContext(t.Context(), "git", "-C", repo, "init", "-q", "--template=")
	cmd.Dir = t.TempDir()
	cmd.Env = env
	require.NoError(t, cmd.Run())
	write := func(name, content string) {
		t.Helper()
		path := filepath.Join(repo, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
	}
	write("flux.yaml", `apiVersion: kustomize.toolkit.fluxcd.io/v1
kind: Kustomization
metadata:
  name: app
  namespace: flux-system
spec:
  interval: 10m
  path: ./app
  sourceRef:
    kind: GitRepository
    name: flux-system
`)
	write("app/kustomization.yaml", `apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources: [configmap.yaml, list.yaml]
`)
	write("app/configmap.yaml", "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: plain}\n")

	for _, tc := range []struct {
		name string
		list string
	}{
		{"inner Items", "apiVersion: v1\nkind: list\nmetadata: {name: outer}\nitems:\n- apiVersion: v1\n  kind: list\n  metadata: {name: inner}\n  Items:\n  - apiVersion: v1\n    kind: ../../outside/evil\n"},
		{"inner long s items", "apiVersion: v1\nkind: list\nmetadata: {name: outer}\nitems:\n- apiVersion: v1\n  kind: list\n  metadata: {name: inner}\n  item\u017F:\n  - apiVersion: v1\n    kind: ../../outside/evil\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hits.Store(0)
			write("app/list.yaml", tc.list)
			var stdout, stderr bytes.Buffer
			code := cli.Run([]string{"--flate", binary, "--path", repo, "--output-dir", out, "--schema-location", schemas, "--restrict-egress"}, env, &stdout, &stderr)
			require.Zero(t, hits.Load(), "loopback canary requests")
			require.Equal(t, 1, code, "stdout: %s\nstderr: %s", stdout.String(), stderr.String())
			comment, err := os.ReadFile(filepath.Join(out, "comment.md"))
			require.NoError(t, err)
			require.Contains(t, string(comment), "resource kind/apiVersion is not a plain name")
		})
	}
}
