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
// Everything the base has is still there, so nothing is deleted.
func headCheckout(t *testing.T, mode string, replicas int, image string) string {
	t.Helper()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "kustomization.yaml"), "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources:\n  - apps.yaml\n")
	writeFile(t, filepath.Join(root, "apps.yaml"), fluxKustomization(t))
	base := filepath.Join("testdata", "fixture", "base", "apps")
	for _, name := range []string{"namespace.yaml", "settings.yaml", "deployment.yaml", "secret.yaml", "obsolete.yaml"} {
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
		"apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources:\n  - namespace.yaml\n  - settings.yaml\n  - deployment.yaml\n  - secret.yaml\n  - obsolete.yaml\n  - added.yaml\n  - role.yaml\n")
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
	Owner       struct {
		Kind, Namespace, Name string
		Approximate           bool `json:"approximate"`
	} `json:"owner"`
	Edits []struct {
		Path   string `json:"path"`
		Change string `json:"change"`
		Old    any    `json:"old"`
		New    any    `json:"new"`
	} `json:"edits"`
}

type liveReport struct {
	Status   string                  `json:"status"`
	Live     struct{ Status string } `json:"live"`
	Changes  []liveRow               `json:"changes"`
	LiveDiff struct {
		Compared      int  `json:"compared"`
		OmittedRBAC   int  `json:"omittedRbac"`
		OmittedPolicy int  `json:"omittedPolicy"`
		DeletedRBAC   int  `json:"deletedRbac"`
		FromInventory bool `json:"deletionsFromInventories"`
		Releases      []struct {
			Name, Method string
			Approximate  bool
		} `json:"releases"`
		Failed []struct{ Kind, Namespace, Name, Reason string } `json:"failed"`
	} `json:"liveDiff"`
	text string
	raw  string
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
	return runFluxplanWithCode(t, head, 0)
}

func runFluxplanWithCode(t *testing.T, head string, wantCode int) liveReport {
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
	report.text, report.raw = stdout.String(), string(data)
	require.Equal(t, wantCode, code, "fluxplan failed:\n%s\n%s", report.text, stderr.String())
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
	// The harness identity cannot list PodDisruptionBudgets. This only warns.
	require.Contains(t, report.text, "Could not read live PodDisruptionBudgets in `fixture`")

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

// withReleases adds three HelmReleases to a head checkout. Each renders one
// ConfigMap, named after the release, from a chart in the checkout. The chart
// no longer sets the data key stale, which the seeded live objects still have.
func withReleases(t *testing.T, root string) {
	t.Helper()
	writeFile(t, filepath.Join(root, "charts", "app", "Chart.yaml"), "apiVersion: v2\nname: app\nversion: 0.1.0\n")
	writeFile(t, filepath.Join(root, "charts", "app", "values.yaml"), "mode: head\n")
	writeFile(t, filepath.Join(root, "charts", "app", "templates", "cm.yaml"),
		"apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: {{ .Release.Name }}-cm\ndata:\n  mode: {{ .Values.mode }}\n")
	var releases strings.Builder
	for _, name := range []string{"ssa", "csa", "unknown"} {
		releases.WriteString("---\napiVersion: helm.toolkit.fluxcd.io/v2\nkind: HelmRelease\nmetadata:\n  name: " + name + "\n  namespace: fixture\n" +
			"spec:\n  interval: 10m\n  chart:\n    spec:\n      chart: ./charts/app\n      sourceRef:\n        kind: GitRepository\n        name: flux-system\n        namespace: flux-system\n" +
			"  values:\n    mode: head\n")
	}
	writeFile(t, filepath.Join(root, "apps", "releases.yaml"), strings.TrimPrefix(releases.String(), "---\n"))
	kustomization := filepath.Join(root, "apps", "kustomization.yaml")
	data, err := os.ReadFile(kustomization)
	require.NoError(t, err)
	writeFile(t, kustomization, string(data)+"  - releases.yaml\n")
}

// The seeded objects carry the managed fields entries that helm-controller
// leaves for each way of applying a release.
func TestLiveDiffTellsHelmReleaseApplyMethodsApart(t *testing.T) {
	head := headCheckout(t, "base", 2, "registry.k8s.io/pause:3.10")
	withReleases(t, head)
	report := runFluxplan(t, head)

	methods := map[string]string{}
	approximate := map[string]bool{}
	for _, release := range report.LiveDiff.Releases {
		methods[release.Name], approximate[release.Name] = release.Method, release.Approximate
	}
	require.Equal(t, map[string]string{"ssa": "server-side", "csa": "client-side", "unknown": "unknown"}, methods, report.text)

	paths := func(row *liveRow) map[string]string {
		changes := map[string]string{}
		for _, edit := range row.Edits {
			changes[edit.Path] = edit.Change
		}
		return changes
	}

	exact := report.row("ConfigMap", "ssa-cm")
	require.NotNil(t, exact, report.text)
	require.False(t, exact.Owner.Approximate, "a server-side apply release is exact")
	require.Equal(t, map[string]string{"data.mode": "changed", "data.stale": "removed"}, paths(exact),
		"server-side apply as helm-controller drops the key the chart stopped rendering")

	for _, name := range []string{"csa-cm", "unknown-cm"} {
		row := report.row("ConfigMap", name)
		require.NotNil(t, row, report.text)
		require.True(t, row.Owner.Approximate, name+" must be marked approximate:\n"+report.text)
		require.Equal(t, map[string]string{"data.mode": "changed"}, paths(row),
			"an approximate diff cannot see a field that the chart removed")
	}
	require.True(t, strings.Contains(report.text, "(approximate)"), report.text)
	require.Contains(t, report.text, "HelmReleases `fixture/csa` and `fixture/unknown` cannot be compared exactly")
	require.Empty(t, report.LiveDiff.Failed, report.text)
	require.Equal(t, "ok", report.Status)
}

func TestLiveCapacityNoFitIsAWarning(t *testing.T) {
	head := headCheckout(t, "base", 1, "registry.k8s.io/pause:3.10")
	path := filepath.Join(head, "apps", "deployment.yaml")
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	text := strings.Replace(string(data), "      containers:", "      nodeSelector:\n        fluxplan-test: unavailable\n      containers:", 1)
	require.NotEqual(t, string(data), text)
	writeFile(t, path, text)
	report := runFluxplan(t, head)
	require.Contains(t, report.text, "⚠️ no fit")
	require.Contains(t, report.text, "```\nCPU  [")
	require.NotContains(t, report.text, "Final requests:")
	require.NotContains(t, report.text, "### Live checks")
	require.Equal(t, "ok", report.Status)
}

func TestLiveCapacityStorageNoFitNamesTheClaim(t *testing.T) {
	head := headCheckout(t, "base", 1, "registry.k8s.io/pause:3.10")
	apps := filepath.Join(head, "apps")
	writeFile(t, filepath.Join(apps, "data.yaml"), "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata:\n  name: data\n  namespace: fixture\nspec:\n  storageClassName: fluxplan-no-such-class\n  accessModes: [ReadWriteOnce]\n  resources:\n    requests:\n      storage: 1Ti\n")
	path := filepath.Join(apps, "kustomization.yaml")
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	writeFile(t, path, string(data)+"  - data.yaml\n")
	report := runFluxplan(t, head)
	require.Contains(t, report.text, "⚠️ no fit")
	require.Contains(t, report.text, "PVC fixture/data requests 1Ti")
	require.Equal(t, "ok", report.Status, report.text)
}

// dropResources removes files from the head's apps directory and from its
// kustomization.yaml, as a pull request that deletes them would.
func dropResources(t *testing.T, root string, names ...string) {
	t.Helper()
	kustomization := filepath.Join(root, "apps", "kustomization.yaml")
	data, err := os.ReadFile(kustomization)
	require.NoError(t, err)
	text := string(data)
	for _, name := range names {
		require.NoError(t, os.Remove(filepath.Join(root, "apps", name)))
		require.Contains(t, text, "  - "+name+"\n")
		text = strings.Replace(text, "  - "+name+"\n", "", 1)
	}
	writeFile(t, kustomization, text)
}

// The apps Kustomization's inventory lists what Flux applied. What the head no
// longer renders is pruned, so it is reported as deleted, by identity.
func TestLiveDiffReportsWhatTheRepoNoLongerRendersAsDeleted(t *testing.T) {
	head := headCheckout(t, "base", 2, "registry.k8s.io/pause:3.10")
	dropResources(t, head, "secret.yaml", "obsolete.yaml", "namespace.yaml")
	report := runFluxplan(t, head)

	require.True(t, report.LiveDiff.FromInventory, report.text)
	obsolete := report.row("ConfigMap", "obsolete")
	require.NotNil(t, obsolete, report.text)
	require.Equal(t, "deleted", obsolete.Action)
	require.Equal(t, "Kustomization", obsolete.Owner.Kind)
	require.Equal(t, "flux-system", obsolete.Owner.Namespace)
	require.Equal(t, "apps", obsolete.Owner.Name)

	secret := report.row("Secret", "credentials")
	require.NotNil(t, secret, report.text)
	require.Equal(t, "deleted", secret.Action)
	require.Equal(t, fixtureNamespace, secret.Namespace)
	require.Empty(t, secret.Edits, "a Secret is reported by identity only")

	namespace := report.row("Namespace", fixtureNamespace)
	require.NotNil(t, namespace, "a cluster-scoped kind is listed without a namespace:\n"+report.text)
	require.Equal(t, "deleted", namespace.Action)
	require.Empty(t, namespace.Namespace)

	require.Nil(t, report.row("ConfigMap", "settings"), "an object in the inventory and in the head is not reported:\n"+report.text)
	require.Nil(t, report.row("Deployment", "web"), report.text)
	for _, text := range []string{report.text, report.raw} {
		require.NotContains(t, text, "fixture-only-placeholder", "no Secret content is read or shown")
		require.NotContains(t, text, "Zml4dHVyZS1vbmx5LXBsYWNlaG9sZGVy", "no Secret content is read or shown")
	}
	require.Equal(t, "ok", report.Status, report.text)
}

// The test identity has no access to core Secrets, so a Secret row can only
// come from the inventory. The cluster still has the Secret.
func TestLiveDiffReadsNoSecretToReportItsDeletion(t *testing.T) {
	client, _ := guarded(t)
	_, err := client.CoreV1().Secrets(fixtureNamespace).Get(t.Context(), "credentials", metav1.GetOptions{})
	require.Error(t, err, "the guard must keep the identity away from Secrets, or this test proves nothing")
	head := headCheckout(t, "base", 2, "registry.k8s.io/pause:3.10")
	dropResources(t, head, "secret.yaml")
	report := runFluxplan(t, head)
	require.NotNil(t, report.row("Secret", "credentials"), report.text)
	require.Empty(t, report.LiveDiff.Failed, report.text)
}

func TestLiveOpenAPIRejectsInvalidDeployment(t *testing.T) {
	head := headCheckout(t, "base", 1, "registry.k8s.io/pause:3.10")
	path := filepath.Join(head, "apps", "deployment.yaml")
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	writeFile(t, path, strings.Replace(string(data), "replicas: 1", "replicas: many", 1))
	report := runFluxplanWithCode(t, head, 1)
	require.Contains(t, report.text, "Deployment `fixture/web`: `/spec/replicas`: got string, want integer")
	require.NotContains(t, report.raw, "openAPIUnavailable")
}

func TestLiveDiffShowsKubectlOwnedDrift(t *testing.T) {
	head := headCheckout(t, "base", 0, "registry.k8s.io/pause:3.10")
	// This head adopts the existing kubectl-applied fixture into the Kustomization.
	writeFile(t, filepath.Join(head, "apps", "added.yaml"), "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: kubectl-drift\n  namespace: fixture\ndata:\n  mode: head\n")
	report := runFluxplan(t, head)
	row := report.row("ConfigMap", "kubectl-drift")
	require.NotNil(t, row, report.text)
	changes := map[string]string{}
	for _, edit := range row.Edits {
		changes[edit.Path] = edit.Change
	}
	require.Equal(t, "changed", changes["data.mode"])
	require.Equal(t, "removed", changes["data.stale"])
}
