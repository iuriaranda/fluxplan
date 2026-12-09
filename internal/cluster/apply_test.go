package cluster_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/iuriaranda/fluxplan/internal/cluster"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

type recordedRequest struct {
	method, path, query, contentType, body string
}

// applyServer serves just enough discovery and object routes for the apply tests.
func applyServer(t *testing.T, objects http.HandlerFunc, discovery ...map[string]string) (*cluster.Client, func() []recordedRequest) {
	t.Helper()
	var mu sync.Mutex
	var requests []recordedRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		requests = append(requests, recordedRequest{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Content-Type"), string(body)})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		for _, extra := range discovery {
			if body, ok := extra[r.URL.Path]; ok {
				_, _ = io.WriteString(w, body)
				return
			}
		}
		switch r.URL.Path {
		case "/apis/apps/v1":
			_, _ = io.WriteString(w, `{"kind":"APIResourceList","groupVersion":"apps/v1","resources":[{"name":"deployments","kind":"Deployment","namespaced":true},{"name":"deployments/status","kind":"Deployment","namespaced":true}]}`)
		case "/api/v1":
			_, _ = io.WriteString(w, `{"kind":"APIResourceList","groupVersion":"v1","resources":[{"name":"namespaces","kind":"Namespace","namespaced":false},{"name":"secrets","kind":"Secret","namespaced":true},{"name":"configmaps","kind":"ConfigMap","namespaced":true}]}`)
		default:
			if strings.HasPrefix(r.URL.Path, "/apis/") && strings.Count(r.URL.Path, "/") == 3 {
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`)
				return
			}
			objects(w, r)
		}
	}))
	t.Cleanup(server.Close)
	client, _, err := cluster.NewClient(writeConfig(t, server.URL, ""), 5*time.Second)
	require.NoError(t, err)
	return client, func() []recordedRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]recordedRequest(nil), requests...)
	}
}

func object(apiVersion, kind, namespace, name string) *unstructured.Unstructured {
	meta := map[string]any{"name": name}
	if namespace != "" {
		meta["namespace"] = namespace
	}
	return &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind, "metadata": meta}}
}

func TestDryRunApplySendsAForcedDryRunAsTheFieldManager(t *testing.T) {
	client, requests := applyServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"web","namespace":"apps"},"spec":{"replicas":1,"revisionHistoryLimit":10}}`)
	})
	desired := object("apps/v1", "Deployment", "apps", "web")
	desired.Object["spec"] = map[string]any{"replicas": int64(1)}

	result, err := client.DryRunApply(t.Context(), desired, "kustomize-controller")
	require.NoError(t, err)
	revisions, _, _ := unstructured.NestedInt64(result.Object, "spec", "revisionHistoryLimit")
	require.EqualValues(t, 10, revisions, "the defaulted object the server returns is what gets diffed")

	var patches []recordedRequest
	for _, request := range requests() {
		if request.method == http.MethodPatch {
			patches = append(patches, request)
		}
	}
	require.Len(t, patches, 1)
	patch := patches[0]
	require.Equal(t, "/apis/apps/v1/namespaces/apps/deployments/web", patch.path)
	require.Equal(t, "application/apply-patch+yaml", patch.contentType)
	query, err := url.ParseQuery(patch.query)
	require.NoError(t, err)
	query.Del("timeout") // client-go adds the request timeout.
	require.Equal(t, url.Values{"dryRun": {"All"}, "force": {"true"}, "fieldManager": {"kustomize-controller"}}, query)
}

func TestDryRunApplyOfASecretNeverReachesTheServer(t *testing.T) {
	client, requests := applyServer(t, func(_ http.ResponseWriter, r *http.Request) { t.Errorf("unexpected %s %s", r.Method, r.URL.Path) })
	secret := object("v1", "Secret", "apps", "token")
	secret.Object["stringData"] = map[string]any{"password": "canary-password"}

	_, err := client.DryRunApply(t.Context(), secret, "kustomize-controller")
	require.ErrorIs(t, err, cluster.ErrBlocked)
	require.Equal(t, "blocked by the dry-run guard", cluster.Reason(err))
	_, err = client.Get(t.Context(), secret)
	require.ErrorIs(t, err, cluster.ErrBlocked)
	for _, request := range requests() {
		require.NotContains(t, request.path, "secrets")
		require.NotContains(t, request.body, "canary-password")
		require.Equal(t, http.MethodGet, request.method, "only discovery may reach the server")
	}
}

func TestGetReportsAMissingObjectAndAMissingKind(t *testing.T) {
	client, _ := applyServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`)
	})
	_, err := client.Get(t.Context(), object("v1", "ConfigMap", "apps", "gone"))
	require.True(t, cluster.IsNotFound(err), "a missing object is created by the render: %v", err)

	_, err = client.Get(t.Context(), object("example.test/v1", "Widget", "apps", "w"))
	require.ErrorIs(t, err, cluster.ErrNoSuchKind)
	require.False(t, cluster.IsNotFound(err), "a missing kind is not a missing object")
	require.Equal(t, "the cluster does not serve this kind", cluster.Reason(err))

	_, err = client.Get(t.Context(), object("v1", "Gadget", "", "g"))
	require.ErrorIs(t, err, cluster.ErrNoSuchKind)
}

func TestReasonNamesTheFailureWithoutTheServerMessage(t *testing.T) {
	client, _ := applyServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403,"message":"configmaps \"x\" is forbidden: data password=canary-password"}`)
	})
	_, err := client.DryRunApply(t.Context(), object("v1", "ConfigMap", "apps", "x"), "kustomize-controller")
	require.Error(t, err)
	require.Equal(t, "forbidden", cluster.Reason(err))
}
