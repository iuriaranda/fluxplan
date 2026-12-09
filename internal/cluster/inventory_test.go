package cluster_test

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/iuriaranda/fluxplan/internal/cluster"
	"github.com/stretchr/testify/require"
)

func TestParseInventoryID(t *testing.T) {
	for _, tt := range []struct {
		id   string
		want cluster.ObjectRef
	}{
		{"default_web_apps_Deployment", cluster.ObjectRef{Group: "apps", Kind: "Deployment", Namespace: "default", Name: "web"}},
		{"default_podinfo__Service", cluster.ObjectRef{Kind: "Service", Namespace: "default", Name: "podinfo"}},
		{"_fixture__Namespace", cluster.ObjectRef{Kind: "Namespace", Name: "fixture"}},
		{"_system__reader_rbac.authorization.k8s.io_ClusterRole", cluster.ObjectRef{Group: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "system:reader"}},
		{"apps_my-secret__Secret", cluster.ObjectRef{Kind: "Secret", Namespace: "apps", Name: "my-secret"}},
	} {
		got, err := cluster.ParseInventoryID(tt.id)
		require.NoError(t, err, tt.id)
		require.Equal(t, tt.want, got, tt.id)
	}
	for _, id := range []string{"", "a", "a_b", "a_b_c", "default_web_apps_", "default__apps_Deployment"} {
		_, err := cluster.ParseInventoryID(id)
		require.Error(t, err, "%q", id)
	}
}

func inventoryServer(t *testing.T, kustomizations, releases http.HandlerFunc) (*cluster.Client, func() []recordedRequest) {
	t.Helper()
	return applyServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/apis/kustomize.toolkit.fluxcd.io/v1/kustomizations":
			kustomizations(w, r)
		case "/apis/helm.toolkit.fluxcd.io/v2/helmreleases":
			releases(w, r)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`)
		}
	}, map[string]string{
		"/apis/kustomize.toolkit.fluxcd.io/v1": `{"kind":"APIResourceList","groupVersion":"kustomize.toolkit.fluxcd.io/v1","resources":[{"name":"kustomizations","kind":"Kustomization","namespaced":true}]}`,
		"/apis/helm.toolkit.fluxcd.io/v2":      `{"kind":"APIResourceList","groupVersion":"helm.toolkit.fluxcd.io/v2","resources":[{"name":"helmreleases","kind":"HelmRelease","namespaced":true}]}`,
	})
}

func TestInventoriesReadsKustomizationAndHelmReleaseInventoriesAcrossPages(t *testing.T) {
	client, requests := inventoryServer(t,
		func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("continue") == "" {
				_, _ = io.WriteString(w, `{"apiVersion":"v1","kind":"List","metadata":{"continue":"page2"},"items":[{"metadata":{"name":"apps","namespace":"flux-system"},
 "spec":{"decryption":{"secretRef":{"name":"sops"}}},
 "status":{"inventory":{"entries":[{"id":"fixture_settings__ConfigMap","v":"v1"},{"id":"_fixture__Namespace","v":"v1"}]}}}]}`)
				return
			}
			_, _ = io.WriteString(w, `{"apiVersion":"v1","kind":"List","metadata":{},"items":[{"metadata":{"name":"empty","namespace":"flux-system"}}]}`)
		},
		func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"apiVersion":"v1","kind":"List","items":[{"metadata":{"name":"chart","namespace":"fixture"},
 "status":{"inventory":{"entries":[{"id":"fixture_chart-cm__Secret","v":"v1"}]}}}]}`)
		})

	got, err := client.Inventories(t.Context())
	require.NoError(t, err)
	require.Equal(t, []cluster.Inventory{
		{Kind: "Kustomization", Namespace: "flux-system", Name: "apps", Objects: []cluster.ObjectRef{
			{Kind: "ConfigMap", Namespace: "fixture", Name: "settings", Version: "v1"},
			{Kind: "Namespace", Name: "fixture", Version: "v1"},
		}},
		{Kind: "Kustomization", Namespace: "flux-system", Name: "empty"},
		{Kind: "HelmRelease", Namespace: "fixture", Name: "chart", Objects: []cluster.ObjectRef{
			{Kind: "Secret", Namespace: "fixture", Name: "chart-cm", Version: "v1"},
		}},
	}, got)

	for _, request := range requests() {
		require.Equal(t, http.MethodGet, request.method, request.path)
		require.NotContains(t, request.path, "secrets")
	}
}

func TestInventoriesSkipsAnEntryItCannotParseAndCountsIt(t *testing.T) {
	client, _ := inventoryServer(t,
		func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"apiVersion":"v1","kind":"List","items":[{"metadata":{"name":"apps","namespace":"flux-system"},
 "status":{"inventory":{"entries":[{"id":"nonsense"},{"id":"fixture_settings__ConfigMap"}]}}}]}`)
		},
		func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"apiVersion":"v1","kind":"List","items":[]}`)
		})
	got, err := client.Inventories(t.Context())
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, 1, got[0].Unreadable)
	require.Len(t, got[0].Objects, 1)
}

func TestInventoriesWithoutHelmControllerStillReadsKustomizations(t *testing.T) {
	client, _ := applyServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/apis/kustomize.toolkit.fluxcd.io/v1/kustomizations" {
			_, _ = io.WriteString(w, `{"apiVersion":"v1","kind":"List","items":[{"metadata":{"name":"apps","namespace":"flux-system"}}]}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}, map[string]string{
		"/apis/kustomize.toolkit.fluxcd.io/v1": `{"kind":"APIResourceList","groupVersion":"kustomize.toolkit.fluxcd.io/v1","resources":[{"name":"kustomizations","kind":"Kustomization","namespaced":true}]}`,
	})
	got, err := client.Inventories(t.Context())
	require.NoError(t, err)
	require.Len(t, got, 1)
}

func TestInventoriesFailsWhenKustomizationsAreNotServed(t *testing.T) {
	client, _ := applyServer(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) })
	_, err := client.Inventories(t.Context())
	require.ErrorIs(t, err, cluster.ErrNoSuchKind)
}

func TestInventoriesReasonNeverCarriesTheServerMessage(t *testing.T) {
	client, _ := inventoryServer(t,
		func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403,"message":"password=canary"}`)
		},
		func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"apiVersion":"v1","kind":"List","items":[]}`)
		})
	_, err := client.Inventories(t.Context())
	require.Error(t, err)
	require.Equal(t, "forbidden", cluster.Reason(err))
	require.False(t, strings.Contains(cluster.Reason(err), "canary"))
}
