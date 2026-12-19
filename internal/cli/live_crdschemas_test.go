package cli_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/iuriaranda/fluxplan/internal/cli"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v4"
)

const crdListRequest = "/apis/apiextensions.k8s.io/v1/customresourcedefinitions?limit=100"

type crdCluster struct {
	*httptest.Server
	mu       sync.Mutex
	requests []string
	// namespacesStatus is the probe's answer for the namespace list; 0 means 200.
	namespacesStatus int
}

func (c *crdCluster) seen() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.requests...)
}

// newCRDCluster serves the live probe and one page of CustomResourceDefinitions.
func newCRDCluster(t *testing.T, status int, items ...string) *crdCluster {
	t.Helper()
	cluster := &crdCluster{}
	cluster.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cluster.mu.Lock()
		cluster.requests = append(cluster.requests, r.Method+" "+r.URL.RequestURI())
		cluster.mu.Unlock()
		switch {
		case r.URL.Path == "/api/v1/nodes" || r.URL.Path == "/api/v1/pods":
			_, _ = io.WriteString(w, `{"items":[]}`)
		case r.URL.Path == "/version":
			_, _ = io.WriteString(w, `{"gitVersion":"v1.30.1"}`)
		case r.URL.Path == "/api/v1/namespaces":
			if cluster.namespacesStatus != 0 {
				w.WriteHeader(cluster.namespacesStatus)
			}
			_, _ = io.WriteString(w, "{}")
		case r.URL.RequestURI() == crdListRequest:
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"metadata":{},"items":[`+strings.Join(items, ",")+`]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(cluster.Close)
	return cluster
}

func crdJSON(t *testing.T, file string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "crds", file))
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, yaml.Unmarshal(data, &doc))
	encoded, err := json.Marshal(doc)
	require.NoError(t, err)
	return string(encoded)
}

func lookaheadCRD(name, group, kind string) string {
	return `{"metadata":{"name":"` + name + `"},"spec":{"group":"` + group + `","names":{"kind":"` + kind + `"},"versions":[{"name":"v1","schema":{"openAPIV3Schema":{"type":"object","properties":{"a":{"type":"string","pattern":"^(?!x)"}}}}}]}}`
}

func runLiveSchemas(t *testing.T, server *crdCluster, build string, args, env []string) (int, string, string, string, string) {
	t.Helper()
	diff := flateResult{stdout: `{"changes":[]}`}
	fake := fakeFlateCommands(t, flateResult{}, diff, flateResult{stdout: build})
	out := t.TempDir()
	var stdout, stderr bytes.Buffer
	args = append([]string{"--flate", fake.path, "--output-dir", out, "--path", fixtureRepo(t), "--mode", "live", "--kubeconfig", liveConfig(t, server.URL, "")}, args...)
	code := cli.Run(args, env, &stdout, &stderr)
	return code, stdout.String(), stderr.String(), readFile(t, filepath.Join(out, "report-full.md")), readFile(t, filepath.Join(out, "changes.json"))
}

const (
	brokenCertificate = "apiVersion: cert-manager.io/v1\nkind: Certificate\nmetadata: {name: web, namespace: demo}\nspec: {secretName: s, issuerRef: {kind: ClusterIssuer}, duration: 5}\n"
	goodKustomization = "apiVersion: kustomize.toolkit.fluxcd.io/v1\nkind: Kustomization\nmetadata: {name: apps, namespace: flux-system}\nspec: {interval: 10m, path: ./apps, prune: true, sourceRef: {kind: GitRepository, name: repo}}\n"
)

func TestLiveValidatesCustomResourcesAgainstClusterCRDs(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	cluster := newCRDCluster(t, 200, crdJSON(t, "cert-manager-certificates.yaml"), crdJSON(t, "flux-kustomizations.yaml"))
	code, comment, stderr, full, changes := runLiveSchemas(t, cluster, brokenCertificate+"---\n"+goodKustomization, nil, nil)
	require.Equal(t, 1, code, stderr)
	require.Contains(t, comment, "❌ 2 resources checked, 1 invalid, 0 skipped (no schema)\nSchemas for custom resources come from the cluster (2 CRD versions).\n")
	require.Contains(t, comment, "- Certificate `demo/web`: `/spec/duration`: got number, want string")
	require.Contains(t, full, "`/spec/issuerRef`")
	require.Contains(t, changes, `"clusterSchemas":{"converted":2,"unconvertible":0}`)
	require.Equal(t, []string{"GET /version", "GET /api/v1/namespaces?limit=1", "GET " + crdListRequest}, cluster.seen())
	left, err := os.ReadDir(tmp)
	require.NoError(t, err)
	for _, entry := range left {
		require.NotContains(t, entry.Name(), "schema", "the converted schemas are removed after the run")
	}
}

func TestLiveWithoutRenderedResourcesDoesNotListCRDs(t *testing.T) {
	cluster := newCRDCluster(t, 200, crdJSON(t, "cert-manager-certificates.yaml"))
	code, comment, stderr, _, changes := runLiveSchemas(t, cluster, "", nil, nil)
	require.Zero(t, code, stderr)
	require.NotContains(t, comment, "Schemas for custom resources")
	require.NotContains(t, changes, "clusterSchemas")
	require.Equal(t, []string{"GET /version", "GET /api/v1/namespaces?limit=1", "GET /api/v1/nodes?limit=100", "GET /api/v1/pods?limit=100"}, cluster.seen())
}

func TestLiveCountsCRDsThatCannotBeConverted(t *testing.T) {
	cluster := newCRDCluster(t, 200, crdJSON(t, "flux-kustomizations.yaml"), lookaheadCRD("things.example.com", "example.com", "Thing"))
	code, comment, stderr, full, changes := runLiveSchemas(t, cluster, goodKustomization+"---\napiVersion: example.com/v1\nkind: Thing\nmetadata: {name: t}\n", nil,
		[]string{"FLUXPLAN_SCHEMA_LOCATIONS=" + schemaMirror})
	require.Zero(t, code, comment+stderr)
	require.Contains(t, comment, "Schemas for custom resources come from the cluster (1 CRD version); 1 could not be converted.\n")
	require.Contains(t, comment, "- CRD `things.example.com` version `v1`: no cluster schema (the schema does not compile)")
	require.Contains(t, full, "- CRD `things.example.com` version `v1`: no cluster schema (the schema does not compile)")
	require.Contains(t, comment, "1 skipped (no schema)")
	require.Contains(t, changes, `"clusterSchemas":{"converted":1,"unconvertible":1,"details":[{"name":"things.example.com","version":"v1","reason":"the schema does not compile"}]}`)
}

func TestLiveRefusedCRDListFailsTheLiveStatusWithTheRBACHint(t *testing.T) {
	cluster := newCRDCluster(t, 403, crdJSON(t, "flux-kustomizations.yaml"))
	output := filepath.Join(t.TempDir(), "step-output")
	code, comment, stderr, _, changes := runLiveSchemas(t, cluster, "apiVersion: example.org/v1\nkind: Widget\nmetadata: {name: demo}\n"+"---\n"+configMap,
		[]string{"--rbac-hint", "Ask the platform team for list on customresourcedefinitions"},
		[]string{"FLUXPLAN_SCHEMA_LOCATIONS=" + schemaMirror, "GITHUB_OUTPUT=" + output})
	require.Zero(t, code, stderr)
	require.Contains(t, comment, "✅ 1 resources checked, 0 invalid, 1 skipped (no schema)\nSchemas for custom resources come from the pinned catalog: the cluster's CRDs could not be listed: the cluster refused the live read (HTTP 403).\n")
	require.Contains(t, comment, "The live sections failed: the cluster refused the live read (HTTP 403). Ask the platform team for list on customresourcedefinitions")
	require.Contains(t, changes, `"status":"partial"`)
	require.Contains(t, changes, `"live":{"status":"failed","reason":"the cluster refused the live read (HTTP 403)"}`)
	require.Contains(t, changes, `"clusterSchemas":{"converted":0,"unconvertible":0,"unavailable":"the cluster refused the live read (HTTP 403)"}`)
	require.Equal(t, "live-status=failed\nlive-status-reason=the cluster refused the live read (HTTP 403)\n", readFile(t, output))
}

func TestLiveFailedCRDListThatIsNotARefusalKeepsTheLiveStatus(t *testing.T) {
	cluster := newCRDCluster(t, 500)
	code, comment, stderr, _, changes := runLiveSchemas(t, cluster, configMap, []string{"--rbac-hint", "ask the admin"},
		[]string{"FLUXPLAN_SCHEMA_LOCATIONS=" + schemaMirror})
	require.Zero(t, code, stderr)
	require.Contains(t, comment, "the cluster's CRDs could not be listed: the server answered HTTP 500.\n")
	require.NotContains(t, comment, "ask the admin")
	require.Contains(t, changes, `"status":"ok"`)
	require.Contains(t, changes, `"live":{"status":"ok"`)
}

func TestLiveDoesNotListCRDsAfterAFailedProbe(t *testing.T) {
	cluster := newCRDCluster(t, 200, crdJSON(t, "cert-manager-certificates.yaml"))
	cluster.namespacesStatus = 403
	code, _, stderr, _, _ := runLiveSchemas(t, cluster, configMap, []string{"--mode", "auto"}, []string{"FLUXPLAN_SCHEMA_LOCATIONS=" + schemaMirror})
	require.Zero(t, code, stderr)
	require.Equal(t, []string{"GET /version", "GET /api/v1/namespaces?limit=1"}, cluster.seen())
}

func staleKustomizationCRD() string {
	return `{"metadata":{"name":"kustomizations.kustomize.toolkit.fluxcd.io"},"spec":{"group":"kustomize.toolkit.fluxcd.io","names":{"kind":"Kustomization"},"versions":[{"name":"v1","served":true,"schema":{"openAPIV3Schema":{"type":"object","properties":{"spec":{"type":"object","properties":{"interval":{"type":"integer"}}}}}}}]}}`
}

func renderedCRD(t *testing.T, file string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "crds", file))
	require.NoError(t, err)
	return string(data)
}

func TestLiveRenderedCRDsOverrideTheClusters(t *testing.T) {
	cluster := newCRDCluster(t, 200, staleKustomizationCRD())
	build := renderedCRD(t, "flux-kustomizations.yaml") + "---\n" + goodKustomization +
		"---\n" + renderedCRD(t, "cert-manager-certificates.yaml") + "---\n" + brokenCertificate
	code, comment, stderr, _, changes := runLiveSchemas(t, cluster, build, nil, []string{"FLUXPLAN_SCHEMA_LOCATIONS=" + schemaMirror})
	require.Equal(t, 1, code, stderr)
	// The stale cluster schema wants an integer interval, so only the rendered
	// CRD accepts "10m". The CRD that is new in the render has a schema too.
	require.Contains(t, comment, "1 invalid, 2 skipped", comment)
	require.NotContains(t, comment, "Kustomization `flux-system/apps`")
	require.Contains(t, comment, "- Certificate `demo/web`: `/spec/duration`: got number, want string")
	require.Contains(t, comment, "Schemas for custom resources come from the cluster (2 CRD versions, 2 from this change).")
	require.Contains(t, changes, `"clusterSchemas":{"converted":2,"fromRender":2,"unconvertible":0}`)
}

func TestLiveStaleClusterCRDRejectsWhenNothingOverridesIt(t *testing.T) {
	cluster := newCRDCluster(t, 200, staleKustomizationCRD())
	code, comment, stderr, _, _ := runLiveSchemas(t, cluster, goodKustomization, nil, []string{"FLUXPLAN_SCHEMA_LOCATIONS=" + schemaMirror})
	require.Equal(t, 1, code, stderr)
	require.Contains(t, comment, "Kustomization `flux-system/apps`: `/spec/interval`")
}

func TestLiveFallsBackToConfiguredCatalogWhenOpenAPIFails(t *testing.T) {
	cluster := newCRDCluster(t, 200, crdJSON(t, "cert-manager-certificates.yaml"))
	code, comment, stderr, _, _ := runLiveSchemas(t, cluster, brokenCertificate+"---\n"+invalidConfigMap, []string{"--schema-location", schemaMirror}, nil)
	require.Equal(t, 1, code, stderr)
	require.Contains(t, comment, "2 resources checked, 2 invalid, 0 skipped")
	require.Contains(t, comment, "Cluster OpenAPI schemas could not be read: the server answered HTTP 404. Using the fallback schema catalog.")
	require.Contains(t, comment, "`/spec/duration`")
	require.Contains(t, comment, "`/data/password`")
}

func TestOfflineValidationIgnoresClusterCRDs(t *testing.T) {
	cluster := newCRDCluster(t, 200, crdJSON(t, "cert-manager-certificates.yaml"))
	code, comment, stderr, _, changes := runLiveSchemas(t, cluster, brokenCertificate+"---\n"+configMap, []string{"--mode", "offline"}, []string{"FLUXPLAN_SCHEMA_LOCATIONS=" + schemaMirror})
	require.Zero(t, code, stderr)
	require.Contains(t, comment, "✅ 1 resources checked, 0 invalid, 1 skipped (no schema)")
	require.NotContains(t, comment, "Schemas for custom resources")
	require.NotContains(t, changes, "clusterSchemas")
	require.Empty(t, cluster.seen())
}
