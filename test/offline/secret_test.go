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

func TestOfflineDiffOmitsSecretValues(t *testing.T) {
	binary := os.Getenv("FLATE_BIN")
	if binary == "" {
		binary = "flate"
	}
	binary, err := exec.LookPath(binary)
	require.NoError(t, err, "locate flate (set FLATE_BIN or put flate on PATH)")
	binary, err = filepath.Abs(binary)
	require.NoError(t, err)

	repo, home, out := t.TempDir(), t.TempDir(), t.TempDir()
	path := "PATH=" + os.Getenv("PATH")
	git := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...)
		cmd.Dir = repo
		cmd.Env = []string{path, "HOME=" + home}
		output, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s", output)
	}
	write := func(file, body string) {
		t.Helper()
		dest := filepath.Join(repo, file)
		require.NoError(t, os.MkdirAll(filepath.Dir(dest), 0o755))
		require.NoError(t, os.WriteFile(dest, []byte(body), 0o644))
	}

	git("init", "-q")
	write("clusters/local/app.yaml", `apiVersion: kustomize.toolkit.fluxcd.io/v1
kind: Kustomization
metadata:
  name: app
  namespace: flux-system
spec:
  interval: 10m
  path: ./kubernetes/app
  prune: true
  sourceRef:
    kind: GitRepository
    name: flux-system
`)
	write("kubernetes/app/kustomization.yaml", `apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources: [configmap.yaml, secret.yaml, rotated.yaml]
`)
	writeValues := func(config, secret, identity, rotated string) {
		t.Helper()
		write("kubernetes/app/configmap.yaml", "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: example\n  namespace: default\ndata:\n  value: "+config+"\n")
		write("kubernetes/app/secret.yaml", "apiVersion: v1\nkind: Secret\nmetadata:\n  name: private\n  namespace: default\nstringData:\n  value: "+secret+"\n")
		write("kubernetes/app/rotated.yaml", "apiVersion: v1\nkind: Secret\nmetadata:\n  name: "+identity+"\n  namespace: default\nstringData:\n  value: "+rotated+"\n")
	}
	const deletedSecret, createdSecret = "secret-deleted-canary", "secret-created-canary"
	const oldSecret, newSecret = "secret-before-canary", "secret-after-canary"
	writeValues("config-before-canary", oldSecret, "retired", deletedSecret)
	git("add", ".")
	git("commit", "-qm", "base")
	writeValues("config-after-canary", newSecret, "introduced", createdSecret)
	git("add", ".")
	git("commit", "-qm", "head")

	var stdout, stderr bytes.Buffer
	code := cli.Run([]string{"--flate", binary, "--path", repo, "--base", "HEAD~1", "--output-dir", out, "--schema-location", offlineSchemas}, []string{path, "HOME=" + home}, &stdout, &stderr)
	require.Zero(t, code, "stdout: %s\nstderr: %s", stdout.String(), stderr.String())
	comment, err := os.ReadFile(filepath.Join(out, "comment.md"))
	require.NoError(t, err)
	require.Contains(t, string(comment), "| 🟡 changed | ConfigMap | `default/example` | Kustomization flux-system/app |")
	require.Contains(t, string(comment), "- config-before-canary\n+ config-after-canary")
	require.Contains(t, string(comment), "| 🟢 created | Secret | `default/introduced` | Kustomization flux-system/app | added |")
	require.Contains(t, string(comment), "| 🔴 deleted | Secret | `default/retired` | Kustomization flux-system/app | removed |")
	require.Contains(t, string(comment), "Secret value changes are never shown.")
	homeEntries, err := os.ReadDir(home)
	require.NoError(t, err)
	require.Empty(t, homeEntries)
	outputs := []string{stdout.String(), stderr.String()}
	entries, err := os.ReadDir(out)
	require.NoError(t, err)
	require.Len(t, entries, 3)
	for _, entry := range entries {
		contents, err := os.ReadFile(filepath.Join(out, entry.Name()))
		require.NoError(t, err)
		outputs = append(outputs, string(contents))
	}
	for _, output := range outputs {
		require.NotContains(t, output, oldSecret)
		require.NotContains(t, output, newSecret)
		require.NotContains(t, output, deletedSecret)
		require.NotContains(t, output, createdSecret)
		require.NotContains(t, output, "default/private")
		require.NotContains(t, output, `"name":"private"`)
	}
}
