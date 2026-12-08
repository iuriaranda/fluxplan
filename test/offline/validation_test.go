//go:build flate

package offline_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/iuriaranda/fluxplan/internal/cli"
	"github.com/stretchr/testify/require"
)

const offlineSchemas = "../../internal/cli/testdata/schemas"

func TestOfflineValidatesRenderedConfigMap(t *testing.T) {
	binary := os.Getenv("FLATE_BIN")
	if binary == "" {
		binary = "flate"
	}
	binary, err := exec.LookPath(binary)
	require.NoError(t, err)
	binary, err = filepath.Abs(binary)
	require.NoError(t, err)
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
resources: [configmap.yaml]
`)
	for _, tc := range []struct {
		name, value, finding string
		exit                 int
	}{
		{"invalid", "[one, two]", "- ConfigMap `demo/example`: `/data/value`: got array, want string", 1},
		{"valid", "one", "✅ 1 resources checked, 0 invalid, 0 skipped (no schema)", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write("app/configmap.yaml", "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: example, namespace: demo}\ndata:\n  value: "+tc.value+"\n")
			var stdout, stderr bytes.Buffer
			code := cli.Run([]string{"--flate", binary, "--path", repo, "--output-dir", out, "--schema-location", offlineSchemas, "--restrict-egress"}, env, &stdout, &stderr)
			require.Equal(t, tc.exit, code, "stdout: %s\nstderr: %s", stdout.String(), stderr.String())
			comment, err := os.ReadFile(filepath.Join(out, "comment.md"))
			require.NoError(t, err)
			require.Contains(t, string(comment), tc.finding)
		})
	}
}
