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
		code := cli.Run([]string{"--flate", binary, "--path", repo, "--base", base, "--output-dir", out, "--schema-location", offlineSchemas}, env, &stdout, &stderr)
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

func TestOfflineRolloutStripAttrs(t *testing.T) {
	binary := offlineFlate(t)

	for _, tc := range []struct {
		name, manifest, before, after string
	}{
		{"chart noise", `apiVersion: v1
kind: ConfigMap
metadata:
  name: chart-noise
  labels: {chart: before}
`, "chart: before", "chart: after"},
		{"checksum", `apiVersion: apps/v1
kind: Deployment
metadata:
  name: checksum-api
  namespace: apps
spec:
  selector:
    matchLabels: {app: api}
  template:
    metadata:
      labels: {app: api}
      annotations: {checksum/config: before}
    spec:
      containers:
      - {name: api, image: example/api, readinessProbe: {}}
`, "checksum/config: before", "checksum/config: after"},
		{"all chart labels", `apiVersion: v1
kind: ConfigMap
metadata:
  name: chart-noise
  labels: {chart: before, helm.sh/chart: before, app.kubernetes.io/version: before}
`, "before", "after"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newRolloutCheckout(t)
			write := fixture.write
			write("owner.yaml", `apiVersion: kustomize.toolkit.fluxcd.io/v1
kind: Kustomization
metadata: {name: apps, namespace: flux-system}
spec:
  path: ./apps
  interval: 10m
  prune: true
  sourceRef: {kind: GitRepository, name: flux-system}
`)
			write("apps/workload.yaml", tc.manifest)
			base := fixture.commit("base", "")
			write("apps/workload.yaml", strings.ReplaceAll(tc.manifest, tc.before, tc.after))
			fixture.commit("head", base)

			if tc.name == "chart noise" {
				args := []string{"diff", "-p", fixture.repo, "--base", base, "-o", "json", "--no-progress"}
				require.NotContains(t, fixture.command(binary, args...), "chart-noise")
				require.Contains(t, fixture.command(binary, append(args, "--strip-attr", "checksum/")...), "chart-noise")
			}
			comment, report := fixture.run(binary, base)
			require.Contains(t, comment, "**0 created / 0 changed / 0 deleted**")
			require.NotContains(t, comment, "checksum/config")
			if tc.name == "checksum" {
				require.Contains(t, comment, "### Rollout impact\n\n1 will roll")
				require.Contains(t, comment, "Deployment `apps/checksum-api` rolls")
				require.Contains(t, report, `"changes":[]`)
				require.Contains(t, report, `"name":"checksum-api"`)
			} else {
				require.NotContains(t, report, "chart-noise")
			}
		})
	}
}

func offlineFlate(t *testing.T) string {
	t.Helper()
	name := os.Getenv("FLATE_BIN")
	if name == "" {
		name = "flate"
	}
	binary, err := exec.LookPath(name)
	require.NoError(t, err, "locate flate (set FLATE_BIN or put flate on PATH)")
	binary, err = filepath.Abs(binary)
	require.NoError(t, err)
	return binary
}

type rolloutCheckout struct {
	t    *testing.T
	repo string
	env  []string
}

func newRolloutCheckout(t *testing.T) rolloutCheckout {
	t.Helper()
	fixture := rolloutCheckout{t, t.TempDir(), []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}}
	fixture.command("git", "init", "-q")
	return fixture
}

func (f rolloutCheckout) command(executable string, args ...string) string {
	f.t.Helper()
	cmd := exec.CommandContext(f.t.Context(), executable, args...)
	cmd.Dir, cmd.Env = f.repo, f.env
	output, err := cmd.CombinedOutput()
	require.NoError(f.t, err, "%s", output)
	return strings.TrimSpace(string(output))
}

func (f rolloutCheckout) write(path, data string) {
	f.t.Helper()
	dest := filepath.Join(f.repo, path)
	require.NoError(f.t, os.MkdirAll(filepath.Dir(dest), 0o755))
	require.NoError(f.t, os.WriteFile(dest, []byte(data), 0o644))
}

func (f rolloutCheckout) commit(message, parent string) string {
	f.t.Helper()
	f.command("git", "add", ".")
	tree := f.command("git", "write-tree")
	args := []string{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit-tree", tree, "-m", message}
	if parent != "" {
		args = append(args, "-p", parent)
	}
	ref := f.command("git", args...)
	f.command("git", "update-ref", "HEAD", ref)
	return ref
}

func (f rolloutCheckout) run(binary, base string) (string, string) {
	f.t.Helper()
	out := f.t.TempDir()
	var stdout, stderr bytes.Buffer
	code := cli.Run([]string{"--flate", binary, "--path", f.repo, "--base", base, "--output-dir", out, "--schema-location", offlineSchemas}, f.env, &stdout, &stderr)
	require.Zero(f.t, code, stderr.String())
	data, err := os.ReadFile(filepath.Join(out, "changes.json"))
	require.NoError(f.t, err)
	return stdout.String(), string(data)
}

func TestOfflineRolloutOwnerLabelChain(t *testing.T) {
	binary := offlineFlate(t)
	f := newRolloutCheckout(t)
	f.write("kustomization.yaml", `apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources: [owner.yaml]
`)
	// The active Kustomization stamps its label on the rendered release,
	// which stamps its own label on the chart's Deployment.
	f.write("owner.yaml", `apiVersion: kustomize.toolkit.fluxcd.io/v1
kind: Kustomization
metadata:
  name: active
  namespace: flux-system
  labels:
    kustomize.toolkit.fluxcd.io/name: stopped
    kustomize.toolkit.fluxcd.io/namespace: owners
spec:
  path: ./apps
  interval: 10m
  prune: true
  sourceRef: {kind: GitRepository, name: flux-system}
`)
	f.write("apps/kustomization.yaml", `apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources: [release.yaml, suspended.yaml]
`)
	f.write("apps/release.yaml", `apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata: {name: local, namespace: flux-system}
spec:
  interval: 10m
  chart:
    spec:
      chart: ./chart
      sourceRef: {kind: GitRepository, name: flux-system}
`)
	f.write("apps/suspended.yaml", `apiVersion: kustomize.toolkit.fluxcd.io/v1
kind: Kustomization
metadata: {name: stopped, namespace: owners}
spec:
  suspend: true
  path: ./stopped
  interval: 10m
  prune: true
  sourceRef: {kind: GitRepository, name: flux-system}
`)
	f.write("chart/Chart.yaml", "apiVersion: v2\nname: local\nversion: 0.1.0\n")
	const deployment = `apiVersion: apps/v1
kind: Deployment
metadata: {name: local-api}
spec:
  selector:
    matchLabels: {app: api}
  template:
    metadata:
      labels: {app: api}
    spec:
      containers:
      - {name: api, image: example/api:before, readinessProbe: {}}
`
	const template = "chart/templates/deployment.yaml"
	f.write(template, deployment)
	base := f.commit("base", "")
	f.write(template, strings.Replace(deployment, "api:before", "api:after", 1))
	f.commit("head", base)

	comment, changes := f.run(binary, base)
	require.Contains(t, comment, "Deployment `flux-system/local-api` rolls")
	require.Contains(t, comment, "Held back: Kustomization `owners/stopped` is suspended")
	require.Contains(t, changes, `"owner":"HelmRelease flux-system/local"`)
	require.Contains(t, changes, `"code":"held-back-suspended"`)
}
