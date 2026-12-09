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
	"go.yaml.in/yaml/v3"
)

const crdListRequest = "/apis/apiextensions.k8s.io/v1/customresourcedefinitions?limit=100"

type crdCluster struct {
	*httptest.Server
	mu       sync.Mutex
	requests []string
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
		case r.URL.Path == "/version":
			_, _ = io.WriteString(w, `{"gitVersion":"v1.30.1"}`)
		case r.URL.Path == "/api/v1/namespaces":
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
	require.Equal(t, []string{"GET /version", "GET /api/v1/namespaces?limit=1"}, cluster.seen())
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

func TestLiveFallsBackToTheCatalogWhenCRDsCannotBeListed(t *testing.T) {
	cluster := newCRDCluster(t, 403, crdJSON(t, "flux-kustomizations.yaml"))
	code, comment, stderr, _, changes := runLiveSchemas(t, cluster, "apiVersion: example.org/v1\nkind: Widget\nmetadata: {name: demo}\n"+"---\n"+configMap, nil,
		[]string{"FLUXPLAN_SCHEMA_LOCATIONS=" + schemaMirror})
	require.Zero(t, code, stderr)
	require.Contains(t, comment, "✅ 1 resources checked, 0 invalid, 1 skipped (no schema)\nSchemas for custom resources come from the pinned catalog: the cluster's CRDs could not be listed: `the cluster refused the live read (HTTP 403)`.\n")
	require.Contains(t, changes, `"clusterSchemas":{"converted":0,"unconvertible":0,"unavailable":"the cluster refused the live read (HTTP 403)"}`)
}

func TestLiveKeepsExplicitSchemaLocationsNextToTheCluster(t *testing.T) {
	cluster := newCRDCluster(t, 200, crdJSON(t, "cert-manager-certificates.yaml"))
	code, comment, stderr, _, _ := runLiveSchemas(t, cluster, brokenCertificate+"---\n"+invalidConfigMap, []string{"--schema-location", schemaMirror}, nil)
	require.Equal(t, 1, code, stderr)
	require.Contains(t, comment, "2 resources checked, 2 invalid, 0 skipped")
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
