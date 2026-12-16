//go:build live

package live_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/iuriaranda/fluxplan/internal/cli"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	applyappsv1 "k8s.io/client-go/applyconfigurations/apps/v1"
)

// flateBinary is the flate that renders the head checkout: FLATE_BIN, or flate on PATH.
func flateBinary(t *testing.T) string {
	t.Helper()
	if path := os.Getenv("FLATE_BIN"); path != "" {
		return path
	}
	path, err := exec.LookPath("flate")
	require.NoError(t, err, "flate is not installed; set FLATE_BIN")
	return path
}

// fluxKustomization returns the apps Kustomization document of testdata/sync.yaml.
func fluxKustomization(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "sync.yaml"))
	require.NoError(t, err)
	for _, doc := range strings.Split(string(data), "\n---\n") {
		if strings.Contains(doc, "kind: Kustomization") {
			return doc
		}
	}
	t.Fatal("testdata/sync.yaml has no Kustomization")
	return ""
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
}

// headCheckout writes a head revision of the fixture: the base with the given
// ConfigMap mode, Deployment replicas and image, a new ConfigMap and a Role.
func headCheckout(t *testing.T, mode string, replicas int, image string) string {
	t.Helper()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "kustomization.yaml"), "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources:\n  - apps.yaml\n")
	writeFile(t, filepath.Join(root, "apps.yaml"), fluxKustomization(t))
	base := filepath.Join("testdata", "fixture", "base", "apps")
	for _, name := range []string{"namespace.yaml", "settings.yaml", "deployment.yaml"} {
		data, err := os.ReadFile(filepath.Join(base, name))
		require.NoError(t, err)
		writeFile(t, filepath.Join(root, "apps", name), string(data))
	}
	apps := filepath.Join(root, "apps")
	writeFile(t, filepath.Join(apps, "settings.yaml"), "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: settings\n  namespace: fixture\ndata:\n  mode: "+mode+"\n")
	deployment, err := os.ReadFile(filepath.Join(base, "deployment.yaml"))
	require.NoError(t, err)
	text := strings.Replace(string(deployment), "replicas: 0", "replicas: "+itoa(replicas), 1)
	text = strings.Replace(text, "registry.k8s.io/pause:3.10", image, 1)
	writeFile(t, filepath.Join(apps, "deployment.yaml"), text)
	writeFile(t, filepath.Join(apps, "added.yaml"), "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: added\n  namespace: fixture\ndata:\n  mode: new\n")
	writeFile(t, filepath.Join(apps, "role.yaml"), "apiVersion: rbac.authorization.k8s.io/v1\nkind: Role\nmetadata:\n  name: reader\n  namespace: fixture\nrules: []\n")
	writeFile(t, filepath.Join(apps, "kustomization.yaml"),
		"apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources:\n  - namespace.yaml\n  - settings.yaml\n  - deployment.yaml\n  - added.yaml\n  - role.yaml\n")
	return root
}

func itoa(n int) string {
	data, _ := json.Marshal(n)
	return string(data)
}

type liveRow struct {
	Action      string `json:"action"`
	Kind        string `json:"kind"`
	Namespace   string `json:"namespace"`
	Name        string `json:"name"`
	WhatChanged string `json:"whatChanged"`
	Edits       []struct {
		Path string `json:"path"`
		Old  any    `json:"old"`
		New  any    `json:"new"`
	} `json:"edits"`
}

type liveReport struct {
	Status   string                  `json:"status"`
	Live     struct{ Status string } `json:"live"`
	Changes  []liveRow               `json:"changes"`
	LiveDiff struct {
		Compared      int                                              `json:"compared"`
		OmittedRBAC   int                                              `json:"omittedRbac"`
		OmittedPolicy int                                              `json:"omittedPolicy"`
		Failed        []struct{ Kind, Namespace, Name, Reason string } `json:"failed"`
	} `json:"liveDiff"`
	text string
}

func (r liveReport) row(kind, name string) *liveRow {
	for i, row := range r.Changes {
		if row.Kind == kind && row.Name == name {
			return &r.Changes[i]
		}
	}
	return nil
}

// runFluxplan runs fluxplan in live mode as the test identity against head.
func runFluxplan(t *testing.T, head string) liveReport {
	t.Helper()
	out := t.TempDir()
	var stdout, stderr bytes.Buffer
	args := []string{"--mode", "live", "--kubeconfig", readerKubeconfig(t), "--path", head, "--flate", flateBinary(t),
		"--output-dir", out, "--schema-location", filepath.Join("..", "..", "internal", "cli", "testdata", "schemas")}
	code := cli.Run(args, []string{"HOME=" + t.TempDir()}, &stdout, &stderr)
	data, err := os.ReadFile(filepath.Join(out, "changes.json"))
	require.NoError(t, err, "fluxplan wrote no report: %s", stderr.String())
	var report liveReport
	require.NoError(t, json.Unmarshal(data, &report))
	report.text = stdout.String()
	require.Zero(t, code, "fluxplan failed:\n%s\n%s", report.text, stderr.String())
	require.Equal(t, "ok", report.Live.Status, report.text)
	return report
}

func TestLiveDiffShowsWhatTheClusterWouldChange(t *testing.T) {
	report := runFluxplan(t, headCheckout(t, "head", 2, "registry.k8s.io/pause:3.9"))

	settings := report.row("ConfigMap", "settings")
	require.NotNil(t, settings, report.text)
	require.Equal(t, "changed", settings.Action)
	require.Equal(t, "data.mode", settings.WhatChanged)

	web := report.row("Deployment", "web")
	require.NotNil(t, web, report.text)
	require.Equal(t, "changed", web.Action)
	require.Contains(t, web.WhatChanged, "image")

	added := report.row("ConfigMap", "added")
	require.NotNil(t, added, report.text)
	require.Equal(t, "created", added.Action)

	require.Nil(t, report.row("Namespace", "fixture"), "an unchanged object must not be listed:\n"+report.text)
	require.Len(t, report.Changes, 3, report.text)
	require.Equal(t, 1, report.LiveDiff.OmittedRBAC, "the Role is counted, not sent:\n"+report.text)
	require.Empty(t, report.LiveDiff.Failed, report.text)
	require.Equal(t, "ok", report.Status, report.text)

	client, _ := guarded(t)
	require.Equal(t, "base", readBase(t, client).Data["mode"], "a live diff must not change the live object")
	_, err := client.CoreV1().ConfigMaps(fixtureNamespace).Get(t.Context(), "added", metav1.GetOptions{})
	require.True(t, apierrors.IsNotFound(err), "a live diff must not create an object: %v", err)
}

// The harness scaled the Deployment as a HorizontalPodAutoscaler would, so
// another field manager owns spec.replicas. The diff must show the rendered
// value without a conflict.
func TestLiveDiffForcesPastAFieldAnotherManagerOwns(t *testing.T) {
	client, _ := guarded(t)
	_, err := client.AppsV1().Deployments(fixtureNamespace).Apply(t.Context(),
		applyappsv1.Deployment("web", fixtureNamespace).WithSpec(applyappsv1.DeploymentSpec().WithReplicas(1)),
		metav1.ApplyOptions{FieldManager: fieldManager, DryRun: []string{metav1.DryRunAll}})
	require.True(t, apierrors.IsConflict(err), "without force the dry run must conflict with the scaler, or this test proves nothing: %v", err)

	report := runFluxplan(t, headCheckout(t, "base", 1, "registry.k8s.io/pause:3.10"))
	web := report.row("Deployment", "web")
	require.NotNil(t, web, report.text)
	require.Equal(t, "spec.replicas", web.WhatChanged)
	require.Len(t, web.Edits, 1)
	require.Equal(t, "spec.replicas", web.Edits[0].Path)
	require.EqualValues(t, 2, web.Edits[0].Old, "the live value is the scaler's")
	require.EqualValues(t, 1, web.Edits[0].New)
	require.Empty(t, report.LiveDiff.Failed, report.text)
}
