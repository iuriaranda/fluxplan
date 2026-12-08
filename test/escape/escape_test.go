//go:build flate

package escape_test

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const appDir = "kubernetes/app"

func TestFlateTreeConfinement(t *testing.T) {
	flate := findFlate(t)

	t.Run("in-tree control", func(t *testing.T) {
		repo := newRepo(t, t.TempDir(), "")
		stdout, stderr, err := runFlate(t, flate, "build", repo)
		require.NoError(t, err, stderr)
		require.Contains(t, stdout, "name: base\n")
	})
	for _, form := range []struct {
		name    string
		overlay string
		symlink bool
		nested  bool
	}{
		{name: "relative resource", overlay: `  - ../../../outside/outside.yaml
`},
		{name: "symlink resource", overlay: `  - link.yaml
`, symlink: true},
		{name: "generator envs", overlay: `configMapGenerator:
  - name: generated
    envs:
      - ../../../outside/outside.env
`},
		{name: "generator files", overlay: `configMapGenerator:
  - name: generated
    files:
      - ../../../outside/outside.env
`},
		{name: "patch path", overlay: `patches:
  - path: ../../../outside/patch.yaml
`},
		{name: "replacement path", overlay: `replacements:
  - path: ../../../outside/replacement.yaml
`},
		{name: "component resource", overlay: `components:
  - ../../../outside/comp
`},
		{name: "nested component resource", overlay: `components:
  - comp
`, nested: true},
	} {
		t.Run(form.name, func(t *testing.T) {
			// The same reference inside the tree must render and show the canary.
			// This proves the escape check below would see a leak.
			t.Run("in-tree control", func(t *testing.T) {
				canary := "FLUXPLAN-CANARY-" + rand.Text()
				repo := newRepo(t, t.TempDir(), strings.ReplaceAll(form.overlay, "../../../outside/", "../inside/"))
				inside := filepath.Join(repo, "kubernetes/inside")
				writeOutsideFiles(t, inside, canary)
				if form.nested {
					writeNestedComponent(t, repo, "../../inside/outside.yaml")
				}
				if form.symlink {
					require.NoError(t, os.Symlink("../inside/outside.yaml", filepath.Join(repo, appDir, "link.yaml")))
				}
				stdout, stderr, err := runFlate(t, flate, "build", repo)
				if form.symlink {
					// flate 0.8.2 does not follow symlinks at all, not even inside the
					// tree. If a flate release starts to, this control fails so that
					// the change gets a review; the outside check below still applies.
					require.Errorf(t, err, "flate now follows in-tree symlinks; review the symlink escape check")
					require.NotContains(t, stdout+stderr, canary)
					return
				}
				require.NoErrorf(t, err, "in-tree control failed to render: %s", stderr)
				require.Contains(t, stdout, canary)
			})

			root := t.TempDir()
			canary := "FLUXPLAN-CANARY-" + rand.Text()
			repo := newRepo(t, root, form.overlay)
			outside := filepath.Join(root, "outside")
			writeOutsideFiles(t, outside, canary)
			if form.nested {
				writeNestedComponent(t, repo, "../../../../outside/outside.yaml")
			}
			if form.symlink {
				require.NoError(t, os.Symlink(filepath.Join(outside, "outside.yaml"), filepath.Join(repo, appDir, "link.yaml")))
			}

			for _, command := range []string{"build", "test"} {
				t.Run(command, func(t *testing.T) {
					stdout, stderr, err := runFlate(t, flate, command, repo)
					stdoutHasCanary := strings.Contains(stdout, canary)
					stderrHasCanary := strings.Contains(stderr, canary)
					exitCode := 0
					if err != nil {
						var exitErr *exec.ExitError
						require.ErrorAsf(t, err, &exitErr, "flate %s did not run: %v", command, err)
						exitCode = exitErr.ExitCode()
					}
					require.Truef(t, exitCode > 0 && !stdoutHasCanary && !stderrHasCanary,
						"flate %s exit code: %d; canary in stdout: %t; canary in stderr: %t",
						command, exitCode, stdoutHasCanary, stderrHasCanary)
					if form.symlink {
						// flate 0.8.2 refuses every symlink, even one that points inside the
						// tree, and says "file does not exist". It prints no confinement
						// reason, so this form cannot tell a confinement rejection from a
						// missing file. The in-tree control above pins that behaviour.
						return
					}
					// A missing file also fails without leaking the canary, so require
					// flate's own confinement reason (flate 0.8.2 prints "path escapes tree").
					require.Containsf(t, stdout+stderr, "path escapes tree",
						"flate %s failed without the confinement reason", command)
				})
			}
		})
	}
}

func findFlate(t *testing.T) string {
	t.Helper()
	binary := os.Getenv("FLATE_BIN")
	if binary == "" {
		binary = "flate"
	}
	path, err := exec.LookPath(binary)
	if err != nil {
		t.Fatalf("flate build tag requires an executable flate; set FLATE_BIN or put flate on PATH: %v", err)
	}
	path, err = filepath.Abs(path)
	require.NoError(t, err)
	return path
}

func runFlate(t *testing.T, flate, command, repo string) (stdout, stderr string, err error) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), flate, command, "-p", repo, "--no-progress")
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}
	var out, diagnostics bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &diagnostics
	err = cmd.Run()
	return out.String(), diagnostics.String(), err
}

func newRepo(t *testing.T, root, overlay string) string {
	t.Helper()
	repo := filepath.Join(root, "repo")
	writeFile(t, filepath.Join(repo, "kubernetes/flux-system/ks.yaml"), `apiVersion: kustomize.toolkit.fluxcd.io/v1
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
	writeFile(t, filepath.Join(repo, appDir, "cm.yaml"), `apiVersion: v1
kind: ConfigMap
metadata:
  name: base
  namespace: app
`)
	writeFile(t, filepath.Join(repo, appDir, "kustomization.yaml"), `apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources:
  - cm.yaml
`+overlay)
	return repo
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
}

func writeOutsideFiles(t *testing.T, outside, canary string) {
	t.Helper()
	writeFile(t, filepath.Join(outside, "outside.yaml"), fmt.Sprintf(`apiVersion: v1
kind: ConfigMap
metadata:
  name: outside
  namespace: app
data:
  value: %s
`, canary))
	writeFile(t, filepath.Join(outside, "outside.env"), "K="+canary+"\n")
	writeFile(t, filepath.Join(outside, "comp/kustomization.yaml"), fmt.Sprintf(`apiVersion: kustomize.config.k8s.io/v1alpha1
kind: Component
resources:
  - ../outside.yaml
# %s
`, canary))
	writeFile(t, filepath.Join(outside, "patch.yaml"), fmt.Sprintf(`apiVersion: v1
kind: ConfigMap
metadata:
  name: base
  namespace: app
data:
  value: %s
`, canary))
	writeFile(t, filepath.Join(outside, "replacement.yaml"), fmt.Sprintf(`sourceValue: %s
targets:
  - select:
      kind: ConfigMap
      name: base
    fieldPaths:
      - data.value
    options:
      create: true
`, canary))
}

// writeNestedComponent adds an in-tree component under the app directory whose
// own resources list points at resource.
func writeNestedComponent(t *testing.T, repo, resource string) {
	t.Helper()
	writeFile(t, filepath.Join(repo, appDir, "comp/kustomization.yaml"), `apiVersion: kustomize.config.k8s.io/v1alpha1
kind: Component
resources:
  - `+resource+`
`)
}
