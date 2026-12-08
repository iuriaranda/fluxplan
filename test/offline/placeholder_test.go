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

func TestOfflineSubstituteFromPlaceholder(t *testing.T) {
	binary := os.Getenv("FLATE_BIN")
	if binary == "" {
		binary = "flate"
	}
	binary, err := exec.LookPath(binary)
	require.NoError(t, err, "locate flate (set FLATE_BIN or put flate on PATH)")
	binary, err = filepath.Abs(binary)
	require.NoError(t, err)

	repo, home, out, temp := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("TMPDIR", temp)
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + temp}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = repo
		cmd.Env = env
		output, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s", output)
	}
	git("init", "-q")

	write := func(file, body string) {
		t.Helper()
		dest := filepath.Join(repo, file)
		require.NoError(t, os.MkdirAll(filepath.Dir(dest), 0o755))
		require.NoError(t, os.WriteFile(dest, []byte(body), 0o644))
	}
	write("kustomization.yaml", `apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources: [clusters/local/components.yaml]
`)
	write("clusters/local/components.yaml", `apiVersion: kustomize.toolkit.fluxcd.io/v1
kind: Kustomization
metadata:
  name: components
  namespace: flux-system
spec:
  interval: 10m
  path: ./kubernetes/app
  prune: true
  sourceRef:
    kind: GitRepository
    name: flux-system
  postBuild:
    substituteFrom:
    - kind: Secret
      name: cluster-config
`)
	write("kubernetes/app/kustomization.yaml", `apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources: [configmap.yaml]
`)
	write("kubernetes/app/configmap.yaml", `apiVersion: v1
kind: ConfigMap
metadata:
  name: app
data:
  host: "${CLUSTER_HOST}"
`)
	write("clusters/local/cluster-config.sops.yaml", `apiVersion: v1
kind: Secret
metadata:
  name: cluster-config
  namespace: flux-system
stringData:
  CLUSTER_HOST: ENC[AES256_GCM,data:placeholder-test-value-canary,iv:x,tag:y,type:str]
sops:
  mac: ENC[AES256_GCM,data:fixture,iv:x,tag:y,type:str]
  age:
  - recipient: placeholder-test-age-canary
`)

	git("add", ".")

	check := exec.CommandContext(t.Context(), binary, "test", "-p", repo, "--no-progress")
	check.Dir = repo
	check.Env = env
	blocked, err := check.CombinedOutput()
	var blockedExit *exec.ExitError
	require.ErrorAs(t, err, &blockedExit)
	require.Equal(t, 1, blockedExit.ExitCode())
	require.Contains(t, string(blocked), "blocked by flux-system/cluster-config (not found)")

	var stdout, stderr bytes.Buffer
	code := cli.Run([]string{"--flate", binary, "--path", repo, "--output-dir", out, "--schema-location", offlineSchemas}, env, &stdout, &stderr)
	require.Zero(t, code, "stdout: %s\nstderr: %s", stdout.String(), stderr.String())
	require.Contains(t, stdout.String(), "- Secret `flux-system/cluster-config` (1 keys)")
	outputs := []string{stdout.String(), stderr.String()}
	for _, name := range []string{"comment.md", "report-full.md", "changes.json"} {
		content, err := os.ReadFile(filepath.Join(out, name))
		require.NoError(t, err)
		outputs = append(outputs, string(content))
	}
	for _, output := range outputs {
		require.NotContains(t, output, "placeholder-test-value-canary")
		require.NotContains(t, output, "placeholder-test-age-canary")
		require.NotContains(t, output, "ENC[")
	}
	entries, err := os.ReadDir(temp)
	require.NoError(t, err)
	require.Empty(t, entries)
}
