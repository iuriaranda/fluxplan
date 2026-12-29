package cli_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/iuriaranda/fluxplan/internal/cli"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"
)

type object = map[string]any

func owned(owner, obj object) object {
	meta := obj["metadata"].(object)
	meta["labels"] = object{
		"kustomize.toolkit.fluxcd.io/name":      owner["name"],
		"kustomize.toolkit.fluxcd.io/namespace": owner["namespace"],
	}
	return obj
}

func helmOwned(release string, obj object) object {
	obj["metadata"].(object)["labels"] = object{
		"helm.toolkit.fluxcd.io/name":      release,
		"helm.toolkit.fluxcd.io/namespace": "fixture",
	}
	return obj
}

// helmStored is an object a HelmRelease applied, with the managed fields entries
// that helm-controller leaves: operations are "Apply" or "Update".
func helmStored(release string, obj object, resourceVersion string, operations ...string) object {
	obj = helmOwned(release, obj)
	meta := obj["metadata"].(object)
	meta["uid"], meta["resourceVersion"], meta["creationTimestamp"] = "old-uid", resourceVersion, "2026-01-01T00:00:00Z"
	// Helm tracks what it applies with these, and flate's render has neither.
	meta["annotations"] = object{"meta.helm.sh/release-name": release, "meta.helm.sh/release-namespace": "fixture"}
	meta["labels"].(object)["app.kubernetes.io/managed-by"] = "Helm"
	var fields []any
	for _, operation := range operations {
		fields = append(fields, object{"manager": "helm-controller", "operation": operation, "apiVersion": "v1"})
	}
	meta["managedFields"] = fields
	return obj
}

var apps = object{"name": "apps", "namespace": "flux-system"}

func ldConfigMap(namespace, name, mode string) object {
	return object{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": object{"name": name, "namespace": namespace}, "data": object{"mode": mode}}
}

func deployment(replicas int) object {
	return object{"apiVersion": "apps/v1", "kind": "Deployment",
		"metadata": object{"name": "web", "namespace": "fixture"},
		"spec": object{"replicas": replicas, "selector": object{"matchLabels": object{"app": "web"}},
			"template": object{"metadata": object{"labels": object{"app": "web"}},
				"spec": object{"containers": []any{object{"name": "web", "image": "registry.example/web:1"}}}}}}
}

// liveFlate is a flate stand-in that renders the given objects: as JSON for
// `build -o json`, as YAML for the plain validation build, and as an empty list
// for the Secret and rollout lookups.
func liveFlate(t *testing.T, objects ...object) string {
	t.Helper()
	return liveFlateWith(t, liveOptions{rendered: objects})
}

// liveOptions is what the fake flate prints. The head and base Secret lists
// are told apart by the path flate is asked to build.
type liveOptions struct {
	crdYAML     string
	rendered    []object
	base        string // the --base revision, empty for none
	diff        string // the output of flate diff
	headSecrets []object
	baseSecrets []object
	headPath    string
	// failHead makes the listing of the head's Secrets and CRDs exit with status 3.
	failHead bool
}

func liveFlateWith(t *testing.T, opts liveOptions) string {
	t.Helper()
	dir := t.TempDir()
	write := func(name string, value any) string {
		data, err := json.Marshal(value)
		require.NoError(t, err)
		file := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(file, data, 0o600))
		return file
	}
	nonNil := func(objects []object) []object {
		if objects == nil {
			return []object{}
		}
		return objects
	}
	list := write("list.json", opts.rendered)
	headSecrets := write("head-secrets.json", nonNil(opts.headSecrets))
	baseSecrets := write("base-secrets.json", nonNil(opts.baseSecrets))
	var docs bytes.Buffer
	for _, obj := range opts.rendered {
		data, err := yaml.Marshal(obj)
		require.NoError(t, err)
		docs.WriteString("---\n")
		docs.Write(data)
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "docs.yaml"), docs.Bytes(), 0o600))
	diff := opts.diff
	if diff == "" {
		diff = "[]"
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "diff.json"), []byte(diff), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "crds.yaml"), []byte(opts.crdYAML), 0o600))
	script := filepath.Join(dir, "flate")
	body := fmt.Sprintf(`#!/bin/sh
path=
previous=
only=0
json=0
for arg in "$@"; do
  [ "$previous" = -p ] && path=$arg
  previous=$arg
  case "$arg" in
    --only-kinds=CustomResourceDefinition) cat %[8]s; exit 0 ;;
    --only-kinds=*) only=1 ;;
    json) json=1 ;;
  esac
done
case "$1" in
  diff) cat %[3]s; exit 0 ;;
  build) ;;
  *) exit 0 ;;
esac
if [ "$only" = 1 ]; then
  if [ "$path" = %[6]s ] && [ %[7]d = 1 ]; then exit 3; fi
  if [ "$path" = %[6]s ]; then cat %[4]s; else cat %[5]s; fi
  exit 0
fi
if [ "$json" = 1 ]; then cat %[1]s; else cat %[2]s; fi
`, shellQuote(list), shellQuote(filepath.Join(dir, "docs.yaml")), shellQuote(filepath.Join(dir, "diff.json")),
		shellQuote(headSecrets), shellQuote(baseSecrets), shellQuote(opts.headPath), map[bool]int{false: 0, true: 1}[opts.failHead], shellQuote(filepath.Join(dir, "crds.yaml")))
	require.NoError(t, os.WriteFile(script, []byte(body), 0o755))
	return script
}

type apiRequest struct{ method, path, query, contentType, body string }

type fakeAPI struct {
	mu          sync.Mutex
	requests    []apiRequest
	live        map[string]object
	patchResult object
	forbid      map[string]bool
	// forbidGet makes the GET of an object answer Forbidden.
	forbidGet map[string]bool
	server    *httptest.Server
	// flux holds the Kustomization and HelmRelease objects the cluster lists,
	// by kind. A cluster that serves neither has noFlux set.
	flux   map[string][]object
	noFlux bool
}

// inventoryOf is a Flux Kustomization or HelmRelease with an inventory of ids.
func inventoryOf(kind, namespace, name string, ids ...string) object {
	var entries []any
	for _, id := range ids {
		entries = append(entries, object{"id": id, "v": "v1"})
	}
	apiVersion := "kustomize.toolkit.fluxcd.io/v1"
	if kind == "HelmRelease" {
		apiVersion = "helm.toolkit.fluxcd.io/v2"
	}
	return object{"apiVersion": apiVersion, "kind": kind, "metadata": object{"name": name, "namespace": namespace},
		"spec":   object{"decryption": object{"secretRef": object{"name": "sops-canary"}}},
		"status": object{"inventory": object{"entries": entries}}}
}

func (a *fakeAPI) serveInventories(items ...object) {
	for _, item := range items {
		kind := item["kind"].(string)
		a.flux[kind] = append(a.flux[kind], item)
	}
}

var objectRoute = regexp.MustCompile(`^/(?:api/v1|apis/apps/v1|apis/tailscale\.com/v1alpha1|apis/apiextensions\.k8s\.io/v1)/(?:namespaces/([^/]+)/)?(configmaps|services|deployments|connectors|namespaces|customresourcedefinitions)/([^/]+)$`)

func routeKey(path string) string {
	match := objectRoute.FindStringSubmatch(path)
	if match == nil {
		return ""
	}
	return match[2] + "/" + match[1] + "/" + match[3]
}

func status(w http.ResponseWriter, code int, reason, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(object{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": reason, "code": code, "message": message})
}

// newFakeAPI serves discovery, GET and dry-run PATCH for a few kinds. A PATCH
// answers with the applied object plus the noise a real server adds, and
// refuses an apply that is not forced, as a field owned by another manager would.
func newFakeAPI(t *testing.T, live map[string]object) *fakeAPI {
	t.Helper()
	api := &fakeAPI{live: live, forbid: map[string]bool{}, forbidGet: map[string]bool{}, flux: map[string][]object{}}
	api.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		api.mu.Lock()
		api.requests = append(api.requests, apiRequest{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Content-Type"), string(body)})
		api.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/apis/apiextensions.k8s.io/v1/customresourcedefinitions":
			if list := api.live["crdList"]; list != nil {
				_ = json.NewEncoder(w).Encode(list)
			} else {
				status(w, http.StatusNotFound, "NotFound", "no route")
			}
			return
		case "/apis/policy/v1/namespaces/fixture/poddisruptionbudgets":
			if r.Method == http.MethodGet && api.live["pdbList"] != nil {
				_ = json.NewEncoder(w).Encode(api.live["pdbList"])
			} else {
				status(w, http.StatusForbidden, "Forbidden", "denied")
			}
			return
		case "/version":
			_, _ = io.WriteString(w, `{"gitVersion":"v1.34.1"}`)
			return
		case "/api/v1/nodes":
			_, _ = io.WriteString(w, `{"items":[{"metadata":{"name":"worker"},"status":{"conditions":[{"type":"Ready","status":"True"}],"allocatable":{"cpu":"2","memory":"4Gi"}}}]}`)
			return
		case "/api/v1/pods":
			_, _ = io.WriteString(w, `{"items":[]}`)
			return
		case "/api/v1/namespaces":
			_, _ = io.WriteString(w, `{}`)
			return
		case "/api/v1":
			_, _ = io.WriteString(w, `{"kind":"APIResourceList","groupVersion":"v1","resources":[{"name":"namespaces","kind":"Namespace","namespaced":false},{"name":"configmaps","kind":"ConfigMap","namespaced":true},{"name":"services","kind":"Service","namespaced":true}]}`)
			return
		case "/apis/apiextensions.k8s.io/v1":
			_, _ = io.WriteString(w, `{"kind":"APIResourceList","groupVersion":"apiextensions.k8s.io/v1","resources":[{"name":"customresourcedefinitions","kind":"CustomResourceDefinition","namespaced":false}]}`)
			return
		case "/apis/tailscale.com/v1alpha1":
			_, _ = io.WriteString(w, `{"kind":"APIResourceList","groupVersion":"tailscale.com/v1alpha1","resources":[{"name":"connectors","kind":"Connector","namespaced":false}]}`)
			return
		case "/apis/apps/v1":
			_, _ = io.WriteString(w, `{"kind":"APIResourceList","groupVersion":"apps/v1","resources":[{"name":"deployments","kind":"Deployment","namespaced":true}]}`)
			return
		case "/apis/kustomize.toolkit.fluxcd.io/v1", "/apis/helm.toolkit.fluxcd.io/v2":
			if api.noFlux {
				status(w, http.StatusNotFound, "NotFound", "not found")
				return
			}
			kind, resource := "Kustomization", "kustomizations"
			if strings.Contains(r.URL.Path, "helm") {
				kind, resource = "HelmRelease", "helmreleases"
			}
			_, _ = fmt.Fprintf(w, `{"kind":"APIResourceList","groupVersion":%q,"resources":[{"name":%q,"kind":%q,"namespaced":true}]}`,
				strings.TrimPrefix(r.URL.Path, "/apis/"), resource, kind)
			return
		case "/apis/kustomize.toolkit.fluxcd.io/v1/kustomizations", "/apis/helm.toolkit.fluxcd.io/v2/helmreleases":
			kind := "Kustomization"
			if strings.Contains(r.URL.Path, "helm") {
				kind = "HelmRelease"
			}
			items := api.flux[kind]
			if items == nil {
				items = []object{}
			}
			_ = json.NewEncoder(w).Encode(object{"apiVersion": "v1", "kind": "List", "items": items})
			return
		}
		key := routeKey(r.URL.Path)
		if key == "" {
			status(w, http.StatusNotFound, "NotFound", "no route")
			return
		}
		switch r.Method {
		case http.MethodGet:
			if api.forbidGet[key] {
				status(w, http.StatusForbidden, "Forbidden", "forbidden: password=canary-password")
				return
			}
			current, ok := api.live[key]
			if !ok {
				status(w, http.StatusNotFound, "NotFound", "not found")
				return
			}
			_ = json.NewEncoder(w).Encode(current)
		case http.MethodPatch:
			if api.forbid[key] {
				status(w, http.StatusForbidden, "Forbidden", "forbidden: password=canary-password")
				return
			}
			if r.URL.Query().Get("force") != "true" {
				status(w, http.StatusConflict, "Conflict", "conflict with another manager")
				return
			}
			if api.patchResult != nil {
				_ = json.NewEncoder(w).Encode(api.patchResult)
				return
			}
			var applied object
			_ = json.Unmarshal(body, &applied)
			meta := applied["metadata"].(object)
			meta["uid"], meta["resourceVersion"], meta["creationTimestamp"] = "new-uid", "9", "2026-01-02T00:00:00Z"
			meta["managedFields"] = []any{object{"manager": r.URL.Query().Get("fieldManager")}}
			// The result keeps the live status, as a real dry run does.
			if current, ok := api.live[key]; ok {
				applied["status"] = current["status"]
			}
			if applied["kind"] == "Deployment" {
				applied["spec"].(object)["revisionHistoryLimit"] = 10
			}
			_ = json.NewEncoder(w).Encode(applied)
		default:
			status(w, http.StatusMethodNotAllowed, "MethodNotAllowed", "no")
		}
	}))
	t.Cleanup(api.server.Close)
	return api
}

// stored returns an object as the server holds it, with Flux's labels and its own noise.
func stored(obj object, resourceVersion string) object {
	meta := obj["metadata"].(object)
	if obj["kind"] != "Service" {
		// Flux labelled what it applied.
		obj = owned(apps, obj)
		meta = obj["metadata"].(object)
	}
	meta["uid"], meta["resourceVersion"], meta["creationTimestamp"] = "old-uid", resourceVersion, "2026-01-01T00:00:00Z"
	meta["managedFields"] = []any{object{"manager": "kustomize-controller"}}
	obj["status"] = object{"observedGeneration": 4}
	return obj
}

func (a *fakeAPI) seen() []apiRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]apiRequest(nil), a.requests...)
}

type liveRun struct {
	api            *fakeAPI
	code           int
	stdout, stderr string
	dir            string
	changes        struct {
		Status  string `json:"status"`
		Changes []struct {
			Action      string `json:"action"`
			Kind        string `json:"kind"`
			Namespace   string `json:"namespace"`
			Name        string `json:"name"`
			WhatChanged string `json:"whatChanged"`
			Source      string `json:"source"`
			Owner       struct {
				Kind, Namespace, Name string
				Approximate           bool
			}
		} `json:"changes"`
		LiveDiff *struct {
			Compared      int `json:"compared"`
			Unchanged     int `json:"unchanged"`
			OmittedRBAC   int `json:"omittedRbac"`
			OmittedPolicy int `json:"omittedPolicy"`
			NotApplied    int `json:"notApplied"`
			DeletedRBAC   int `json:"deletedRbac"`
			DeletedPolicy int `json:"deletedPolicy"`
			Unreadable    int `json:"inventoryUnreadable"`

			NoFluxOwner     bool `json:"noFluxOwner"`
			OptOutUnchecked int  `json:"optOutUnchecked"`
			HeldBack        []struct{ Kind, Namespace, Name, Reason string }
			NoInventory     []struct{ Kind, Namespace, Name string }

			HelmHooks                int    `json:"helmHooks"`
			DeletionsFromInventories bool   `json:"deletionsFromInventories"`
			DeletionsUnavailable     string `json:"deletionsUnavailable"`
			Releases                 []struct {
				Namespace, Name, Method string
				Approximate             bool
			} `json:"releases"`
			Failed []struct{ Kind, Namespace, Name, Reason string }
		} `json:"liveDiff"`
	}
}

func runLive(t *testing.T, api *fakeAPI, rendered ...object) liveRun {
	t.Helper()
	return runLiveWith(t, api, liveOptions{rendered: rendered})
}

// runLiveWith runs live mode. With a base it builds in a git repository, as
// the Secret comparison needs one.
func runLiveWith(t *testing.T, api *fakeAPI, opts liveOptions) liveRun {
	t.Helper()
	run := liveRun{api: api, dir: t.TempDir()}
	config := liveConfig(t, api.server.URL, "")
	path := t.TempDir()
	if opts.base != "" {
		path = fixtureRepo(t)
	}
	opts.headPath = path
	var stdout, stderr bytes.Buffer
	args := []string{"--mode", "live", "--path", path, "--flate", liveFlateWith(t, opts), "--output-dir", run.dir, "--kubeconfig", config, "--schema-location", schemaMirror}
	if opts.base != "" {
		args = append(args, "--base", opts.base)
	}
	run.code = cli.Run(args, nil, &stdout, &stderr)
	run.stdout, run.stderr = stdout.String(), stderr.String()
	require.NoError(t, json.Unmarshal([]byte(readFile(t, filepath.Join(run.dir, "changes.json"))), &run.changes))
	return run
}

func TestLiveDiffShowsCreatedAndChangedKustomizationObjects(t *testing.T) {
	api := newFakeAPI(t, map[string]object{
		"namespaces//fixture":         stored(object{"apiVersion": "v1", "kind": "Namespace", "metadata": object{"name": "fixture"}}, "3"),
		"configmaps/fixture/settings": stored(ldConfigMap("fixture", "settings", "base"), "4"),
		"deployments/fixture/web":     stored(withDefaults(deployment(3)), "5"),
	})
	run := runLive(t, api,
		owned(apps, object{"apiVersion": "v1", "kind": "Namespace", "metadata": object{"name": "fixture"}}),
		owned(apps, ldConfigMap("fixture", "settings", "head")),
		owned(apps, ldConfigMap("fixture", "added", "head")),
		owned(apps, deployment(1)),
	)

	require.Zero(t, run.code, run.stderr)
	require.Equal(t, "ok", run.changes.Status)
	type row struct{ action, kind, name, what string }
	var rows []row
	for _, c := range run.changes.Changes {
		require.Equal(t, "Kustomization", c.Owner.Kind)
		require.Equal(t, "flux-system", c.Owner.Namespace)
		require.Equal(t, "apps", c.Owner.Name)
		rows = append(rows, row{c.Action, c.Kind, c.Namespace + "/" + c.Name, c.WhatChanged})
	}
	require.ElementsMatch(t, []row{
		{"changed", "ConfigMap", "fixture/settings", "data.mode"},
		{"changed", "Deployment", "fixture/web", "spec.replicas"},
		{"created", "ConfigMap", "fixture/added", "added"},
	}, rows, "the server's uid, resourceVersion, managedFields and status must not show as changes")
	require.Equal(t, 4, run.changes.LiveDiff.Compared)
	require.Equal(t, 1, run.changes.LiveDiff.Unchanged)

	for _, want := range []string{
		"### Cluster\n\nConnected to the cluster at `" + api.server.URL + "` (Kubernetes v1.34.1) with read-only access.",
		"The rendered diff compares those objects with the cluster.",
		"**1 created / 2 changed / 0 deleted**",
		"| 🟡 changed | Deployment | `fixture/web` | Kustomization flux-system/apps | spec.replicas |",
		"| 🟢 created | ConfigMap | `fixture/added` | Kustomization flux-system/apps | added |",
		"spec.replicas:\n- 3\n+ 1",
	} {
		require.Contains(t, run.stdout, want)
	}
	require.NotContains(t, run.stdout, "· offline")
	require.NotContains(t, run.stdout, "### Live checks")
	require.NotContains(t, run.stdout, "Live diff against the cluster at")
	require.NotContains(t, run.stdout, "Live rollout facts are not part of this release yet.")
	require.Less(t, strings.Index(run.stdout, "### Cluster"), strings.Index(run.stdout, "### Rendered diff"))
}

func withDefaults(obj object) object {
	obj["spec"].(object)["revisionHistoryLimit"] = 10
	return obj
}

func TestLiveDiffSendsForcedDryRunAppliesAsKustomizeController(t *testing.T) {
	api := newFakeAPI(t, map[string]object{"configmaps/fixture/settings": stored(ldConfigMap("fixture", "settings", "base"), "4")})
	run := runLive(t, api, owned(apps, ldConfigMap("fixture", "settings", "head")))
	require.Zero(t, run.code, run.stderr)

	patches := 0
	for _, request := range api.seen() {
		require.Contains(t, []string{http.MethodGet, http.MethodPatch}, request.method)
		if request.method != http.MethodPatch {
			continue
		}
		patches++
		query := request.query
		for _, option := range []string{"dryRun=All", "force=true", "fieldManager=kustomize-controller"} {
			require.Contains(t, strings.Split(query, "&"), option)
		}
		require.Equal(t, "application/apply-patch+yaml", request.contentType)
	}
	require.Equal(t, 1, patches)
}

func TestLiveDiffDropsSecretsRBACAndAdmissionPoliciesBeforeAnyClusterCall(t *testing.T) {
	api := newFakeAPI(t, nil)
	rendered := []object{
		owned(apps, object{"apiVersion": "v1", "kind": "Secret", "metadata": object{"name": "token", "namespace": "fixture"}, "stringData": object{"password": "canary-password"}}),
		owned(apps, object{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "Role", "metadata": object{"name": "r", "namespace": "fixture"}}),
		owned(apps, object{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "RoleBinding", "metadata": object{"name": "rb", "namespace": "fixture"}}),
		owned(apps, object{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRole", "metadata": object{"name": "c"}}),
		owned(apps, object{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRoleBinding", "metadata": object{"name": "cb"}}),
		owned(apps, object{"apiVersion": "admissionregistration.k8s.io/v1", "kind": "ValidatingAdmissionPolicy", "metadata": object{"name": "p"}}),
		owned(apps, object{"apiVersion": "admissionregistration.k8s.io/v1", "kind": "ValidatingAdmissionPolicyBinding", "metadata": object{"name": "pb"}}),
		owned(apps, object{"apiVersion": "admissionregistration.k8s.io/v1beta1", "kind": "MutatingAdmissionPolicy", "metadata": object{"name": "m"}}),
		owned(apps, ldConfigMap("fixture", "settings", "head")),
	}
	run := runLive(t, api, rendered...)
	require.Zero(t, run.code, run.stderr)

	for _, request := range api.seen() {
		for _, word := range []string{"secrets", "roles", "rolebindings", "clusterroles", "clusterrolebindings", "admissionregistration", "rbac.authorization", "policies", "policybindings"} {
			require.NotContains(t, request.path, word, "%s %s", request.method, request.path)
		}
		require.NotContains(t, request.body, "canary-password")
	}
	require.Equal(t, 4, run.changes.LiveDiff.OmittedRBAC)
	require.Equal(t, 3, run.changes.LiveDiff.OmittedPolicy)
	require.Equal(t, 1, run.changes.LiveDiff.Compared)
	require.Contains(t, run.stdout, "RBAC objects omitted: 4 (a server-side dry run of those kinds needs escalate and bind). Admission policy objects omitted: 3.")
	require.NotContains(t, run.stdout, "canary-password")
}

func patchesFor(api *fakeAPI, manager string) int {
	count := 0
	for _, request := range api.seen() {
		if request.method == http.MethodPatch && strings.Contains(request.query, "fieldManager="+manager) && strings.Contains(request.query, "force=true") {
			count++
		}
	}
	return count
}

func TestLiveDiffAppliesHelmReleaseObjectsAsHelmController(t *testing.T) {
	for _, tt := range []struct {
		name        string
		operations  []string
		method      string
		approximate bool
	}{
		{"server-side apply is exact", []string{"Apply"}, "server-side", false},
		{"a leftover Update entry next to an Apply entry is still server-side", []string{"Update", "Apply"}, "server-side", false},
		{"client-side apply is approximate", []string{"Update"}, "client-side", true},
		{"no helm-controller entry is approximate", nil, "unknown", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			api := newFakeAPI(t, map[string]object{
				"configmaps/fixture/chart-cm": helmStored("chart", ldConfigMap("fixture", "chart-cm", "base"), "4", tt.operations...),
			})
			run := runLive(t, api, helmOwned("chart", ldConfigMap("fixture", "chart-cm", "head")))
			require.Zero(t, run.code, run.stderr)

			require.Equal(t, 1, patchesFor(api, "helm-controller"), "a HelmRelease-owned object is applied as helm-controller with force")
			require.Zero(t, patchesFor(api, "kustomize-controller"))
			require.Len(t, run.changes.Changes, 1)
			row := run.changes.Changes[0]
			require.Equal(t, "data.mode", row.WhatChanged)
			require.Equal(t, "HelmRelease", row.Owner.Kind)
			require.Equal(t, "chart", row.Owner.Name)
			require.Equal(t, tt.approximate, row.Owner.Approximate)
			require.Len(t, run.changes.LiveDiff.Releases, 1)
			release := run.changes.LiveDiff.Releases[0]
			require.Equal(t, "chart", release.Name)
			require.Equal(t, tt.method, release.Method)
			require.Equal(t, tt.approximate, release.Approximate)

			mark := "HelmRelease fixture/chart (approximate)"
			if tt.approximate {
				// The mark is next to the HelmRelease in the summary row and in the drill-down heading.
				require.Contains(t, run.stdout, "| `"+mark+"` | data.mode |")
				require.Contains(t, run.stdout, "#### `"+mark+"`\n")
				require.Contains(t, run.stdout, "HelmRelease `fixture/chart` cannot be compared exactly")
			} else {
				require.NotContains(t, run.stdout, "(approximate)")
				require.NotContains(t, run.stdout, "cannot be compared exactly")
			}
		})
	}
}

func TestLiveDiffTreatsAReleaseWithoutLiveObjectsAsExact(t *testing.T) {
	api := newFakeAPI(t, nil)
	run := runLive(t, api, helmOwned("chart", ldConfigMap("fixture", "chart-cm", "head")))
	require.Zero(t, run.code, run.stderr)
	require.Len(t, run.changes.Changes, 1)
	require.Equal(t, "created", run.changes.Changes[0].Action)
	require.False(t, run.changes.Changes[0].Owner.Approximate, "nothing is live, so nothing is approximated")
	require.Equal(t, "new", run.changes.LiveDiff.Releases[0].Method)
	require.NotContains(t, run.stdout, "(approximate)")
}

func TestLiveDiffMarksOnlyTheApproximateRelease(t *testing.T) {
	api := newFakeAPI(t, map[string]object{
		"configmaps/fixture/a-cm": helmStored("a", ldConfigMap("fixture", "a-cm", "base"), "4", "Apply"),
		"configmaps/fixture/b-cm": helmStored("b", ldConfigMap("fixture", "b-cm", "base"), "5", "Update"),
	})
	run := runLive(t, api, helmOwned("a", ldConfigMap("fixture", "a-cm", "head")), helmOwned("b", ldConfigMap("fixture", "b-cm", "head")))
	require.Zero(t, run.code, run.stderr)
	require.Contains(t, run.stdout, "HelmRelease fixture/b (approximate)")
	require.NotContains(t, run.stdout, "HelmRelease fixture/a (approximate)")
	require.Contains(t, run.stdout, "| HelmRelease fixture/a |")
}

func TestLiveDiffReportsAnObjectItCannotCompareWithoutTheServerMessage(t *testing.T) {
	api := newFakeAPI(t, map[string]object{
		"services/fixture/api":        stored(object{"apiVersion": "v1", "kind": "Service", "metadata": object{"name": "api", "namespace": "fixture"}}, "2"),
		"configmaps/fixture/settings": stored(ldConfigMap("fixture", "settings", "base"), "4"),
	})
	api.forbid["services/fixture/api"] = true
	run := runLive(t, api,
		owned(apps, object{"apiVersion": "v1", "kind": "Service", "metadata": object{"name": "api", "namespace": "fixture"}}),
		owned(apps, ldConfigMap("fixture", "settings", "head")),
		owned(apps, object{"apiVersion": "example.test/v1", "kind": "Widget", "metadata": object{"name": "w", "namespace": "fixture"}}),
	)
	require.Zero(t, run.code, "a partial live diff is not a failed run: %s", run.stderr)
	require.Equal(t, "partial", run.changes.Status)
	require.Len(t, run.changes.LiveDiff.Failed, 2)
	require.Len(t, run.changes.Changes, 1, "the other objects are still compared")
	require.Contains(t, run.stdout, "⚠️ 2 objects could not be compared live:")
	require.Contains(t, run.stdout, "Service `fixture/api` (forbidden)")
	require.Contains(t, run.stdout, "Widget `fixture/w` (the cluster does not serve this kind)")
	require.NotContains(t, run.stdout, "canary-password")
}

func TestLiveDiffReportsAMatchingClusterAsNoChanges(t *testing.T) {
	api := newFakeAPI(t, map[string]object{"configmaps/fixture/settings": stored(ldConfigMap("fixture", "settings", "head"), "4")})
	run := runLive(t, api, owned(apps, ldConfigMap("fixture", "settings", "head")))
	require.Zero(t, run.code, run.stderr)
	require.Contains(t, run.stdout, "No changes. The cluster already matches the rendered objects, and every object in the Flux inventories is still in the head.")
	require.Equal(t, "ok", run.changes.Status)
}

func TestLiveDiffIsSkippedInOfflineMode(t *testing.T) {
	api := newFakeAPI(t, nil)
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	args := []string{"--mode", "offline", "--path", t.TempDir(), "--flate", liveFlate(t, owned(apps, ldConfigMap("fixture", "settings", "head"))), "--output-dir", dir, "--kubeconfig", liveConfig(t, api.server.URL, ""), "--schema-location", schemaMirror}
	require.Zero(t, cli.Run(args, nil, &stdout, &stderr), stdout.String()+stderr.String())
	require.Empty(t, api.seen())
	require.NotContains(t, readFile(t, filepath.Join(dir, "changes.json")), "liveDiff")
}

func secretObject(namespace, name string, labels object) object {
	meta := object{"name": name, "namespace": namespace}
	if labels != nil {
		meta["labels"] = labels
	}
	return object{"apiVersion": "v1", "kind": "Secret", "metadata": meta, "data": object{"token": "c2VjcmV0LWNhbmFyeQ=="}, "stringData": object{"token": "secret-canary"}}
}

type rowKey struct{ action, kind, namespace, name, source, owner string }

func rowsOf(run liveRun) []rowKey {
	var rows []rowKey
	for _, c := range run.changes.Changes {
		rows = append(rows, rowKey{c.Action, c.Kind, c.Namespace, c.Name, c.Source, c.Owner.Kind + " " + c.Owner.Namespace + "/" + c.Owner.Name})
	}
	return rows
}

func TestLiveDeletionsComeFromTheFluxInventories(t *testing.T) {
	api := newFakeAPI(t, map[string]object{
		"configmaps/fixture/settings":   stored(ldConfigMap("fixture", "settings", "head"), "4"),
		"configmaps/fixture/chart-live": helmStored("chart", ldConfigMap("fixture", "chart-live", "head"), "6", "Apply"),
	})
	api.serveInventories(
		inventoryOf("Kustomization", "flux-system", "apps",
			"fixture_settings__ConfigMap",
			"fixture_gone__ConfigMap",
			"fixture_old-secret__Secret",
			"fixture_listed__Secret",
			"_old-namespace__Namespace",
			"_system__reader_rbac.authorization.k8s.io_ClusterRole",
			"_limits_admissionregistration.k8s.io_ValidatingAdmissionPolicy",
		),
		inventoryOf("HelmRelease", "fixture", "chart", "fixture_chart-cm__ConfigMap"),
		inventoryOf("Kustomization", "flux-system", "elsewhere", "fixture_unrelated__ConfigMap"),
	)
	run := runLiveWith(t, api, liveOptions{
		rendered: []object{
			owned(apps, ldConfigMap("fixture", "settings", "head")),
			helmOwned("chart", ldConfigMap("fixture", "chart-live", "head")),
		},
		headSecrets: []object{secretObject("fixture", "kept", nil), secretObject("fixture", "listed", nil)},
	})

	require.Zero(t, run.code, run.stderr)
	require.Equal(t, "ok", run.changes.Status)
	require.ElementsMatch(t, []rowKey{
		{"deleted", "ConfigMap", "fixture", "gone", "live", "Kustomization flux-system/apps"},
		{"deleted", "Secret", "fixture", "old-secret", "live", "Kustomization flux-system/apps"},
		{"deleted", "Namespace", "", "old-namespace", "live", "Kustomization flux-system/apps"},
		{"deleted", "ConfigMap", "fixture", "chart-cm", "live", "HelmRelease fixture/chart"},
		{"created", "Secret", "fixture", "kept", "live", " /"},
	}, rowsOf(run), "an object in an inventory and in the head is not reported, nor is an owner that the head does not render")
	require.Equal(t, 1, run.changes.LiveDiff.DeletedRBAC)
	require.Equal(t, 1, run.changes.LiveDiff.DeletedPolicy)
	require.True(t, run.changes.LiveDiff.DeletionsFromInventories)

	require.Contains(t, run.stdout, "Deletions and Secret rows come from the Flux inventories.")
	require.Less(t, strings.Index(run.stdout, "Deletions and Secret rows come from the Flux inventories."), strings.Index(run.stdout, "### Rendered diff"))
	require.Contains(t, run.stdout, "RBAC objects deleted but not listed: 1. Admission policy objects deleted but not listed: 1.")
	require.Contains(t, run.stdout, "**1 created / 0 changed / 4 deleted**")
	require.Contains(t, run.stdout, "| 🔴 deleted | Secret | `fixture/old-secret` |")
	require.Contains(t, run.stdout, "| 🔴 deleted | Namespace | `old-namespace` |")
	require.NotContains(t, run.stdout, "Deletions are not shown")
	for _, leaked := range []string{"secret-canary", "c2VjcmV0LWNhbmFyeQ==", "sops-canary"} {
		require.NotContains(t, run.stdout, leaked)
		require.NotContains(t, readFile(t, filepath.Join(run.dir, "changes.json")), leaked)
	}
}

func TestLiveDeletionsNeverTouchSecretsInTheCluster(t *testing.T) {
	api := newFakeAPI(t, nil)
	api.serveInventories(inventoryOf("Kustomization", "flux-system", "apps", "fixture_old-secret__Secret"))
	run := runLiveWith(t, api, liveOptions{rendered: []object{owned(apps, ldConfigMap("fixture", "settings", "head"))}})
	require.Zero(t, run.code, run.stderr)
	require.Contains(t, rowsOf(run), rowKey{"deleted", "Secret", "fixture", "old-secret", "live", "Kustomization flux-system/apps"})
	for _, request := range api.seen() {
		require.NotContains(t, request.path, "secrets", "a deleted Secret is known by identity only")
	}
}

func TestLiveDeletionsDoNotReportAnObjectThatMovedOrIsACRDInTheHead(t *testing.T) {
	api := newFakeAPI(t, map[string]object{"configmaps/fixture/moved": stored(ldConfigMap("fixture", "moved", "base"), "4")})
	api.serveInventories(inventoryOf("Kustomization", "flux-system", "legacy",
		"fixture_moved__ConfigMap",
		"_foos.example.test_apiextensions.k8s.io_CustomResourceDefinition",
		"_bars.example.test_apiextensions.k8s.io_CustomResourceDefinition",
	), inventoryOf("Kustomization", "flux-system", "apps"))
	crd := object{"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition", "metadata": object{"name": "foos.example.test"}}
	run := runLiveWith(t, api, liveOptions{
		rendered: []object{
			owned(apps, ldConfigMap("fixture", "moved", "head")),
			owned(object{"name": "legacy", "namespace": "flux-system"}, ldConfigMap("fixture", "other", "head")),
		},
		headSecrets: []object{crd},
	})
	require.Zero(t, run.code, run.stderr)
	var deletions []string
	for _, row := range rowsOf(run) {
		if row.action == "deleted" {
			deletions = append(deletions, row.name)
		}
	}
	require.Equal(t, []string{"bars.example.test"}, deletions, "the moved ConfigMap and the CRD that the head renders are not deleted")
}

func TestLiveDeletionsListADeletedWorkloadInTheRolloutSection(t *testing.T) {
	api := newFakeAPI(t, nil)
	api.serveInventories(inventoryOf("Kustomization", "flux-system", "apps", "fixture_web_apps_Deployment"))
	run := runLiveWith(t, api, liveOptions{rendered: []object{owned(apps, ldConfigMap("fixture", "settings", "head"))}})
	require.Zero(t, run.code, run.stderr)
	require.Contains(t, rowsOf(run), rowKey{"deleted", "Deployment", "fixture", "web", "live", "Kustomization flux-system/apps"})
	require.Contains(t, run.stdout, "fixture/web")
	require.Contains(t, run.stdout, "### Rollout impact\n\n1 deleted\n\n- 🗑️ Deployment `fixture/web` deleted", "a deleted workload counts in the rollout summary")
	require.NotContains(t, run.stdout, "null", "an object known by identity has no content to show")
}

func TestLiveDeletionsReportAnInventoryEntryItCannotRead(t *testing.T) {
	api := newFakeAPI(t, nil)
	api.serveInventories(inventoryOf("Kustomization", "flux-system", "apps", "nonsense", "fixture_gone__ConfigMap"))
	run := runLiveWith(t, api, liveOptions{rendered: []object{owned(apps, ldConfigMap("fixture", "settings", "head"))}})
	require.Zero(t, run.code, run.stderr)
	require.Equal(t, 1, run.changes.LiveDiff.Unreadable)
	require.Equal(t, "partial", run.changes.Status, "an entry that cannot be read may hide a deletion")
	require.Contains(t, run.stdout, "1 inventory entry could not be read")
}

func TestLiveDeletionsWithoutReadableInventoriesSayDeletionsAreNotShown(t *testing.T) {
	api := newFakeAPI(t, map[string]object{
		"configmaps/fixture/settings": stored(ldConfigMap("fixture", "settings", "head"), "4"),
		"configmaps/fixture/gone":     stored(ldConfigMap("fixture", "gone", "head"), "5"),
	})
	api.noFlux = true
	run := runLive(t, api, owned(apps, ldConfigMap("fixture", "settings", "head")))

	require.Zero(t, run.code, run.stderr)
	require.Equal(t, "partial", run.changes.Status)
	require.Equal(t, "the cluster does not serve this kind", run.changes.LiveDiff.DeletionsUnavailable)
	require.False(t, run.changes.LiveDiff.DeletionsFromInventories)
	require.Contains(t, run.stdout, "Deletions are not shown, because the Flux inventories could not be read (the cluster does not serve this kind). Pass `--base` (or FLUXPLAN_BASE) to list them from the base comparison.")
	require.NotContains(t, run.stdout, "0 deleted", "a count of zero deletions would claim that nothing is deleted")
	require.NotContains(t, run.stdout, "No changes. The cluster already matches the rendered objects.")
	require.Contains(t, run.stdout, "No created or changed objects. Deletions are not shown, so this is not a statement that nothing will be pruned.")
}

func TestLiveDeletionsFallBackToTheBaseWhenTheInventoriesCannotBeRead(t *testing.T) {
	api := newFakeAPI(t, map[string]object{"configmaps/fixture/settings": stored(ldConfigMap("fixture", "settings", "base"), "4")})
	api.noFlux = true
	other := object{"name": "legacy", "namespace": "flux-system"}
	diff := fmt.Sprintf(`[{"changes":[{"status":"removed","apiVersion":"v1","kind":"ConfigMap","namespace":"fixture","name":"gone",`+
		`"parent":{"kind":"Kustomization","namespace":%q,"name":%q},"old":{"data":{"mode":"base"}}}]}]`, other["namespace"], other["name"])
	run := runLiveWith(t, api, liveOptions{
		base: "main", diff: diff,
		rendered:    []object{owned(apps, ldConfigMap("fixture", "settings", "head"))},
		headSecrets: []object{secretObject("fixture", "new-secret", nil)},
	})
	require.Zero(t, run.code, run.stderr)
	require.Equal(t, "partial", run.changes.Status)
	require.ElementsMatch(t, []rowKey{
		{"changed", "ConfigMap", "fixture", "settings", "live", "Kustomization flux-system/apps"},
		{"deleted", "ConfigMap", "fixture", "gone", "base", "Kustomization flux-system/legacy"},
		{"created", "Secret", "fixture", "new-secret", "base", "Kustomization /"},
	}, rowsOf(run), "the base comparison supplies the deletions and the Secret rows")
	require.Contains(t, run.stdout, "Deletions and Secret rows come from the offline comparison with base `main`, because the Flux inventories could not be read (the cluster does not serve this kind).")
}

func TestLiveDeletionsIgnoreTheBaseComparisonOnceTheInventoriesAreRead(t *testing.T) {
	api := newFakeAPI(t, map[string]object{
		"configmaps/fixture/settings": stored(ldConfigMap("fixture", "settings", "base"), "4"),
		"configmaps/fixture/moved":    stored(ldConfigMap("fixture", "moved", "base"), "5"),
	})
	api.serveInventories(inventoryOf("Kustomization", "flux-system", "legacy", "fixture_gone__ConfigMap", "fixture_moved__ConfigMap"))
	legacy := object{"namespace": "flux-system", "name": "legacy"}
	removed := func(name string) string {
		return fmt.Sprintf(`{"status":"removed","apiVersion":"v1","kind":"ConfigMap","namespace":"fixture","name":%q,`+
			`"parent":{"kind":"Kustomization","namespace":%q,"name":%q},"old":{"data":{"mode":"base"}}}`, name, legacy["namespace"], legacy["name"])
	}
	diff := `[{"changes":[` + removed("gone") + `,` + removed("moved") + `,` + removed("ghost") + `]}]`
	run := runLiveWith(t, api, liveOptions{
		base: "main", diff: diff,
		rendered:    []object{owned(apps, ldConfigMap("fixture", "settings", "head")), owned(apps, ldConfigMap("fixture", "moved", "head")), owned(legacy, ldConfigMap("fixture", "stays", "head"))},
		headSecrets: []object{secretObject("fixture", "new-secret", nil)},
		baseSecrets: []object{secretObject("fixture", "old-secret", nil)},
	})
	require.Zero(t, run.code, run.stderr)
	require.Equal(t, "ok", run.changes.Status)
	require.ElementsMatch(t, []rowKey{
		{"changed", "ConfigMap", "fixture", "settings", "live", "Kustomization flux-system/apps"},
		{"changed", "ConfigMap", "fixture", "moved", "live", "Kustomization flux-system/apps"},
		{"created", "ConfigMap", "fixture", "stays", "live", "Kustomization flux-system/legacy"},
		{"deleted", "ConfigMap", "fixture", "gone", "live", "Kustomization flux-system/legacy"},
		{"created", "Secret", "fixture", "new-secret", "live", " /"},
	}, rowsOf(run), "base rows are not used: ghost is not in an inventory, old-secret is not either, and moved is rendered")
	require.Contains(t, run.stdout, "Deletions and Secret rows come from the Flux inventories.")
	require.NotContains(t, run.stdout, "offline comparison")
}

func TestLiveDiffKeepsTheNoteAboutOmittedChecksumsAndChartMetadata(t *testing.T) {
	api := newFakeAPI(t, map[string]object{"configmaps/fixture/settings": stored(ldConfigMap("fixture", "settings", "head"), "4")})
	run := runLive(t, api, owned(apps, ldConfigMap("fixture", "settings", "head")))
	require.Contains(t, run.stdout, "Checksum annotations and Helm chart metadata are omitted.")
	require.Contains(t, run.stdout, "Live objects are compared as the cluster would store them.")
	require.Greater(t, strings.Index(run.stdout, "Checksum annotations and Helm chart metadata are omitted."), strings.Index(run.stdout, "### Rendered diff"))
	require.NotContains(t, run.stdout[strings.Index(run.stdout, "### Rendered diff"):], "Live diff against the cluster at")
}

func TestLiveDiffSkipsWhatFluxDoesNotApply(t *testing.T) {
	annotated := func(obj object, annotations object) object {
		obj["metadata"].(object)["annotations"] = annotations
		return obj
	}
	api := newFakeAPI(t, map[string]object{
		"configmaps/fixture/present":  stored(ldConfigMap("fixture", "present", "base"), "4"),
		"configmaps/fixture/kept":     stored(ldConfigMap("fixture", "kept", "base"), "5"),
		"configmaps/fixture/disabled": stored(ldConfigMap("fixture", "disabled", "base"), "6"),
	})
	labelled := owned(apps, ldConfigMap("fixture", "labelled", "head"))
	labelled["metadata"].(object)["labels"].(object)["kustomize.toolkit.fluxcd.io/reconcile"] = "disabled"
	run := runLive(t, api,
		owned(apps, annotated(ldConfigMap("fixture", "ignored", "head"), object{"kustomize.toolkit.fluxcd.io/ssa": "Ignore"})),
		owned(apps, annotated(ldConfigMap("fixture", "present", "head"), object{"kustomize.toolkit.fluxcd.io/ssa": "IfNotPresent"})),
		owned(apps, annotated(ldConfigMap("fixture", "absent", "head"), object{"kustomize.toolkit.fluxcd.io/ssa": "IfNotPresent"})),
		owned(apps, annotated(ldConfigMap("fixture", "disabled", "head"), object{"kustomize.toolkit.fluxcd.io/reconcile": "disabled"})),
		labelled,
		owned(apps, annotated(ldConfigMap("fixture", "kept", "head"), object{"kustomize.toolkit.fluxcd.io/ssa": "Merge"})),
	)

	require.Zero(t, run.code, run.stderr)
	var rows []string
	for _, c := range run.changes.Changes {
		rows = append(rows, c.Action+" "+c.Name)
	}
	require.ElementsMatch(t, []string{"created absent", "changed kept"}, rows,
		"IfNotPresent still creates a missing object, and any other value applies as usual")
	require.Equal(t, 4, run.changes.LiveDiff.NotApplied)
	require.Equal(t, 2, run.changes.LiveDiff.Compared)
	for _, request := range run.api.seen() {
		for _, name := range []string{"ignored", "present", "disabled", "labelled"} {
			if request.method == "PATCH" {
				require.NotContains(t, request.path, "/"+name, "an object Flux does not apply must not be dry-run applied")
			}
		}
	}
	require.Contains(t, run.stdout, "Objects that Flux does not apply, so they are not compared: 4")
}

func TestLiveDiffIgnoresKustomizeMarkersOnHelmReleaseObjects(t *testing.T) {
	api := newFakeAPI(t, nil)
	obj := helmOwned("chart", ldConfigMap("fixture", "chart-cm", "head"))
	obj["metadata"].(object)["annotations"] = object{
		"kustomize.toolkit.fluxcd.io/ssa":       "Ignore",
		"kustomize.toolkit.fluxcd.io/reconcile": "disabled",
	}
	run := runLive(t, api, obj)
	require.Zero(t, run.code, run.stderr)
	require.Len(t, run.changes.Changes, 1, "helm-controller does not read kustomize-controller's markers")
	require.Zero(t, run.changes.LiveDiff.NotApplied)
	require.Equal(t, 1, run.changes.LiveDiff.Compared)
}

func helmRelease(name, serverSideApply string) object {
	spec := object{}
	if serverSideApply != "" {
		spec["upgrade"] = object{"serverSideApply": serverSideApply}
	}
	return object{"apiVersion": "helm.toolkit.fluxcd.io/v2", "kind": "HelmRelease",
		"metadata": object{"name": name, "namespace": "fixture"}, "spec": spec}
}

func releaseMethods(run liveRun) map[string]string {
	methods := map[string]string{}
	for _, release := range run.changes.LiveDiff.Releases {
		methods[release.Name] = release.Method
	}
	return methods
}

func TestLiveDiffLeavesHelmHooksOutBeforeAnyClusterCall(t *testing.T) {
	api := newFakeAPI(t, nil)
	hook := ldConfigMap("fixture", "chart-hook", "head")
	// flate stamps no owner labels on a hook, so it looks like an unlabelled object.
	hook["metadata"].(object)["annotations"] = object{"helm.sh/hook": "pre-upgrade", "helm.sh/hook-delete-policy": "hook-succeeded"}
	run := runLive(t, api, hook, helmOwned("chart", ldConfigMap("fixture", "chart-cm", "head")))
	require.Zero(t, run.code, run.stderr)
	require.Len(t, run.changes.Changes, 1)
	require.Equal(t, "chart-cm", run.changes.Changes[0].Name)
	require.Equal(t, 1, run.changes.LiveDiff.HelmHooks)
	require.Equal(t, 1, run.changes.LiveDiff.Compared)
	require.Contains(t, run.stdout, "Helm hooks not compared: 1")
	for _, request := range api.seen() {
		require.NotContains(t, request.path, "chart-hook", "a hook must not reach the cluster")
	}
}

func TestLiveDiffTreatsUpgradeServerSideApplyDisabledAsClientSide(t *testing.T) {
	for _, tt := range []struct {
		setting, method string
		approximate     bool
	}{{"disabled", "client-side", true}, {"enabled", "server-side", false}, {"", "server-side", false}} {
		t.Run(tt.setting, func(t *testing.T) {
			api := newFakeAPI(t, map[string]object{
				"configmaps/fixture/chart-cm": helmStored("chart", ldConfigMap("fixture", "chart-cm", "base"), "4", "Apply"),
			})
			run := runLive(t, api, helmRelease("chart", tt.setting), helmOwned("chart", ldConfigMap("fixture", "chart-cm", "head")))
			require.Zero(t, run.code, run.stderr)
			require.Equal(t, tt.method, releaseMethods(run)["chart"])
			require.Equal(t, tt.approximate, run.changes.LiveDiff.Releases[0].Approximate)
		})
	}
}

func TestLiveDiffCallsAReleaseUnknownWhenItsObjectsCannotBeRead(t *testing.T) {
	api := newFakeAPI(t, nil)
	api.forbidGet["configmaps/fixture/chart-cm"] = true
	run := runLive(t, api, helmOwned("chart", ldConfigMap("fixture", "chart-cm", "head")), helmOwned("chart", ldConfigMap("fixture", "chart-new", "head")))
	require.Equal(t, "unknown", releaseMethods(run)["chart"], "a failed read says nothing about the release, so it is not new")
	require.True(t, run.changes.LiveDiff.Releases[0].Approximate)
	require.Len(t, run.changes.LiveDiff.Failed, 1)
}

func TestLiveDiffCarriesHelmsTrackingMetadataIntoTheDryRun(t *testing.T) {
	api := newFakeAPI(t, map[string]object{
		"configmaps/fixture/chart-cm": helmStored("chart", ldConfigMap("fixture", "chart-cm", "base"), "4", "Apply"),
	})
	run := runLive(t, api, helmOwned("chart", ldConfigMap("fixture", "chart-cm", "base")))
	require.Zero(t, run.code, run.stderr)
	require.Empty(t, run.changes.Changes, "an unchanged server-side object must not show Helm's own metadata as removed")
	require.Equal(t, 1, run.changes.LiveDiff.Unchanged)
	var sent string
	for _, request := range api.seen() {
		if request.method == "PATCH" {
			sent = request.body
		}
	}
	require.Contains(t, sent, `"meta.helm.sh/release-name":"chart"`)
	require.Contains(t, sent, `"meta.helm.sh/release-namespace":"fixture"`)
	require.Contains(t, sent, `"app.kubernetes.io/managed-by":"Helm"`)
}

func TestLiveDiffDoesNotCopyHelmMetadataOntoKustomizationObjectsOrNewObjects(t *testing.T) {
	live := helmStored("chart", ldConfigMap("fixture", "kust-cm", "base"), "4", "Apply")
	api := newFakeAPI(t, map[string]object{"configmaps/fixture/kust-cm": live})
	run := runLive(t, api, ldConfigMap("fixture", "kust-cm", "base"), helmOwned("chart", ldConfigMap("fixture", "chart-new", "head")))
	require.Zero(t, run.code, run.stderr)
	for _, request := range api.seen() {
		if request.method == "PATCH" {
			require.NotContains(t, request.body, "meta.helm.sh", "only a HelmRelease's objects carry Helm's metadata, and only when they are live")
		}
	}
}

func TestLiveDiffComparesAnIfNotPresentObjectOfAHelmRelease(t *testing.T) {
	api := newFakeAPI(t, map[string]object{
		"configmaps/fixture/chart-cm": helmStored("chart", ldConfigMap("fixture", "chart-cm", "base"), "4", "Apply"),
	})
	obj := helmOwned("chart", ldConfigMap("fixture", "chart-cm", "head"))
	obj["metadata"].(object)["annotations"] = object{"kustomize.toolkit.fluxcd.io/ssa": "IfNotPresent"}
	run := runLive(t, api, obj)
	require.Zero(t, run.code, run.stderr)
	require.Zero(t, run.changes.LiveDiff.NotApplied, "helm-controller does not read kustomize-controller's markers")
	require.Len(t, run.changes.Changes, 1)
	require.Contains(t, run.changes.Changes[0].WhatChanged, "data.mode")
}

func TestLiveDiffSortsTheReleases(t *testing.T) {
	api := newFakeAPI(t, nil)
	run := runLive(t, api,
		helmOwned("b", ldConfigMap("fixture", "b-cm", "head")), helmOwned("c", ldConfigMap("fixture", "c-cm", "head")), helmOwned("a", ldConfigMap("fixture", "a-cm", "head")))
	var names []string
	for _, release := range run.changes.LiveDiff.Releases {
		names = append(names, release.Name)
	}
	require.Equal(t, []string{"a", "b", "c"}, names)
}

func TestLiveDiffWarnsOnceAboutApproximateReleasesThatHaveRows(t *testing.T) {
	live := map[string]object{}
	var rendered []object
	for _, name := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		live["configmaps/fixture/"+name+"-cm"] = helmStored(name, ldConfigMap("fixture", name+"-cm", "base"), "4", "Update")
		rendered = append(rendered, helmOwned(name, ldConfigMap("fixture", name+"-cm", "head")))
	}
	// A client-side release with no change has no row, so it needs no warning.
	live["configmaps/fixture/quiet-cm"] = helmStored("quiet", ldConfigMap("fixture", "quiet-cm", "base"), "4", "Update")
	rendered = append(rendered, helmOwned("quiet", ldConfigMap("fixture", "quiet-cm", "base")))
	run := runLive(t, newFakeAPI(t, live), rendered...)
	require.Zero(t, run.code, run.stderr)
	require.Equal(t, 1, strings.Count(run.stdout, "cannot be compared exactly"), "one line, not one per release")
	require.Contains(t, run.stdout, "HelmReleases `fixture/a`, `fixture/b`, `fixture/c`, `fixture/d`, `fixture/e` and 3 more cannot be compared exactly")
	require.NotContains(t, run.stdout, "fixture/quiet`")
}

func TestLiveDiffReportsMissingRenderedCRD(t *testing.T) {
	api := newFakeAPI(t, map[string]object{"crdList": {"items": []any{}}})
	run := runLiveWith(t, api, liveOptions{
		rendered: []object{owned(apps, object{"apiVersion": "example.test/v1", "kind": "Widget", "metadata": object{"name": "w", "namespace": "fixture"}})},
		crdYAML: `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: widgets.example.test
spec:
  group: example.test
  names:
    kind: Widget
  versions:
    - name: v1
      served: true
`,
	})
	require.Contains(t, run.stdout, "Widget `fixture/w` (the CRD is not installed)")
}

func TestLiveDiffRemovesOnlyReclaimedUndeclaredFields(t *testing.T) {
	for _, manager := range []struct{ name, operation string }{
		{"kubectl", "Apply"}, {"kubectl", "Update"}, {"before-first-apply", "Update"}, {"kustomize-controller", "Update"},
	} {
		t.Run(manager.name+manager.operation, func(t *testing.T) {
			live := stored(ldConfigMap("fixture", "settings", "manual"), "4")
			live["data"].(object)["stale"] = "manual"
			live["data"].(object)["shared"] = "retained"
			fields := func(name, op string, keys object) object {
				return object{"manager": name, "operation": op, "apiVersion": "v1", "fieldsType": "FieldsV1", "fieldsV1": object{"f:data": keys}}
			}
			live["metadata"].(object)["managedFields"] = []any{
				fields(manager.name, manager.operation, object{"f:mode": object{}, "f:stale": object{}, "f:shared": object{}}),
				fields("another-controller", "Update", object{"f:shared": object{}}),
			}
			api := newFakeAPI(t, map[string]object{"configmaps/fixture/settings": live})
			api.patchResult = stored(ldConfigMap("fixture", "settings", "head"), "5")
			api.patchResult["data"].(object)["stale"] = "manual"
			api.patchResult["data"].(object)["shared"] = "retained"
			run := runLive(t, api, owned(apps, ldConfigMap("fixture", "settings", "head")))
			require.Contains(t, run.stdout, "data.stale")
			require.Contains(t, run.stdout, "data.mode")
			require.NotContains(t, run.stdout, "data.shared")
		})
	}
}

func TestLiveDiffReclaimsListItemsByKeyAndKeepsHPAReplicas(t *testing.T) {
	head := owned(apps, deployment(1))
	delete(head["spec"].(object), "replicas")
	live := stored(deployment(3), "4")
	pod := live["spec"].(object)["template"].(object)["spec"].(object)
	pod["containers"] = append([]any{object{"name": "manual", "image": "example.test/manual"}}, pod["containers"].([]any)...)
	live["metadata"].(object)["managedFields"] = []any{
		object{"manager": "kubectl", "operation": "Update", "apiVersion": "apps/v1", "fieldsType": "FieldsV1", "fieldsV1": object{
			"f:spec": object{"f:template": object{"f:spec": object{"f:containers": object{
				`k:{"name":"manual"}`: object{".": object{}, "f:name": object{}, "f:image": object{}},
			}}}}}},
		object{"manager": "horizontal-pod-autoscaler", "operation": "Update", "subresource": "scale", "apiVersion": "apps/v1", "fieldsType": "FieldsV1", "fieldsV1": object{"f:spec": object{"f:replicas": object{}}}},
	}
	api := newFakeAPI(t, map[string]object{"deployments/fixture/web": live})
	api.patchResult = live
	run := runLive(t, api, head)
	require.Contains(t, run.stdout, "removed manual container")
	require.NotContains(t, run.stdout, "spec.replicas")
}
