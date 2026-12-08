//go:build flate

package offline_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/iuriaranda/fluxplan/internal/cli"
	"github.com/stretchr/testify/require"
)

func TestOfflineRollout(t *testing.T) {
	binary := os.Getenv("FLATE_BIN")
	if binary == "" {
		binary = "flate"
	}
	binary, err := exec.LookPath(binary)
	require.NoError(t, err, "locate flate (set FLATE_BIN or put flate on PATH)")
	binary, err = filepath.Abs(binary)
	require.NoError(t, err)

	repo, home, out := t.TempDir(), t.TempDir(), t.TempDir()
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...)
		cmd.Dir, cmd.Env = repo, env
		output, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s", output)
		return strings.TrimSpace(string(output))
	}
	write := func(file, body string) {
		t.Helper()
		dest := filepath.Join(repo, file)
		require.NoError(t, os.MkdirAll(filepath.Dir(dest), 0o755))
		require.NoError(t, os.WriteFile(dest, []byte(body), 0o644))
	}

	git("init", "-q")
	write("kustomization.yaml", `apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources: [apps.yaml]
`)
	const fluxOwner = `apiVersion: kustomize.toolkit.fluxcd.io/v1
kind: Kustomization
metadata:
  name: apps
  namespace: flux-system
spec:
  interval: 10m
  path: ./apps
  prune: true
  sourceRef:
    kind: GitRepository
    name: flux-system
`
	write("apps.yaml", fluxOwner)
	write("apps/kustomization.yaml", `apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources: [deployment.yaml, pvc.yaml]
`)
	write("apps/pvc.yaml", `apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: data
  namespace: apps
spec:
  accessModes: [ReadWriteOnce]
  resources:
    requests:
      storage: 1Gi
`)
	const deployment = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: api
  namespace: apps
spec:
  selector:
    matchLabels: {app: api}
  template:
    metadata:
      labels: {app: api}
    spec:
      containers:
      - name: api
        image: example/app:before
        env:
        - name: EXAMPLE
          value: rollout-env-canary
        volumeMounts:
        - name: data
          mountPath: /data
      volumes:
      - name: data
        persistentVolumeClaim:
          claimName: data
`
	write("apps/deployment.yaml", deployment)
	git("add", ".")
	base := git("commit-tree", git("write-tree"), "-m", "base")
	write("apps/deployment.yaml", strings.Replace(deployment, "app:before", "app:after", 1))
	git("add", ".")
	git("update-ref", "HEAD", git("commit-tree", git("write-tree"), "-p", base, "-m", "head"))

	run := func(t *testing.T) (string, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := cli.Run([]string{"--flate", binary, "--path", repo, "--base", base, "--output-dir", out}, env, &stdout, &stderr)
		require.Zero(t, code, "stdout: %s\nstderr: %s", stdout.String(), stderr.String())
		read := func(name string) string {
			t.Helper()
			data, err := os.ReadFile(filepath.Join(out, name))
			require.NoError(t, err)
			require.NotContains(t, string(data), "rollout-env-canary")
			return string(data)
		}
		comment := read("comment.md")
		require.Equal(t, comment, stdout.String())
		require.NotContains(t, stderr.String(), "rollout-env-canary")
		_ = read("report-full.md")
		return comment, read("changes.json")
	}
	t.Run("surge and readiness", func(t *testing.T) {
		comment, changes := run(t)
		require.Contains(t, comment, "it needs the ReadWriteOnce volume `data`")
		require.Contains(t, comment, "No readiness probe on container `api`")
		require.Contains(t, changes, `"code":"surge-pvc"`)
		require.Contains(t, changes, `"code":"no-readiness"`)
	})
	t.Run("suspended owner", func(t *testing.T) {
		write("apps.yaml", fluxOwner+"  suspend: true\n")
		cmd := exec.CommandContext(t.Context(), binary, "build", "-p", repo, "--only-kinds=PersistentVolumeClaim,Kustomization,HelmRelease", "-o", "json", "--no-progress")
		cmd.Dir, cmd.Env = repo, env
		output, err := cmd.Output()
		require.NoError(t, err)
		if !strings.Contains(string(output), `"suspend"`) {
			t.Skip("flate does not include the suspended Kustomization in the filtered head render")
		}
		comment, changes := run(t)
		if strings.Contains(comment, "entries withheld for Kustomization flux-system/apps: suspended on current") {
			t.Skip("flate withholds the suspended Kustomization’s workloads from the diff")
		}
		require.Contains(t, comment, "Held back: Kustomization `flux-system/apps` is suspended")
		require.Contains(t, changes, `"code":"held-back-suspended"`)
	})
}
