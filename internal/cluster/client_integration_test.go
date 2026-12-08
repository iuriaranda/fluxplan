package cluster_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/iuriaranda/fluxplan/internal/cluster"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func TestGuardedClientGo(t *testing.T) {
	type request struct{ method, dryRun, contentType, force, manager string }
	var mu sync.Mutex
	var requests []request
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, request{r.Method, r.URL.Query().Get("dryRun"), r.Header.Get("Content-Type"), r.URL.Query().Get("force"), r.URL.Query().Get("fieldManager")})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/namespaces/test/configmaps":
			_, _ = io.WriteString(w, `{"apiVersion":"v1","kind":"ConfigMapList","items":[]}`)
		default:
			_, _ = io.WriteString(w, `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"example"}}`)
		}
	}))
	t.Cleanup(server.Close)
	host := server.URL
	cfg, _, err := cluster.NewConfig(writeConfig(t, host, ""), time.Second)
	require.NoError(t, err)
	typed, err := kubernetes.NewForConfig(cfg)
	require.NoError(t, err)
	dyn, err := dynamic.NewForConfig(cfg)
	require.NoError(t, err)
	httpClient, err := rest.HTTPClientFor(cfg)
	require.NoError(t, err)
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	ctx := t.Context()
	maps := typed.CoreV1().ConfigMaps("test")
	deployments := typed.AppsV1().Deployments("test")
	secrets := typed.CoreV1().Secrets("test")
	resource := dyn.Resource(schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}).Namespace("test")
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "example"}}
	deployment := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "example"}}
	obj := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "example"}}}
	applyOptions := metav1.ApplyOptions{Force: true, FieldManager: "kustomize-controller"}

	t.Run("blocked", func(t *testing.T) {
		_, err := maps.Create(ctx, cm, metav1.CreateOptions{})
		require.ErrorIs(t, err, cluster.ErrBlocked)
		_, err = maps.Update(ctx, cm, metav1.UpdateOptions{})
		require.ErrorIs(t, err, cluster.ErrBlocked)
		require.ErrorIs(t, maps.Delete(ctx, "example", metav1.DeleteOptions{DryRun: []string{"All"}}), cluster.ErrBlocked)
		require.ErrorIs(t, maps.DeleteCollection(ctx, metav1.DeleteOptions{}, metav1.ListOptions{}), cluster.ErrBlocked)
		_, err = deployments.Create(ctx, deployment, metav1.CreateOptions{})
		require.ErrorIs(t, err, cluster.ErrBlocked)
		_, err = deployments.Update(ctx, deployment, metav1.UpdateOptions{})
		require.ErrorIs(t, err, cluster.ErrBlocked)
		require.ErrorIs(t, deployments.Delete(ctx, "example", metav1.DeleteOptions{}), cluster.ErrBlocked)
		require.ErrorIs(t, deployments.DeleteCollection(ctx, metav1.DeleteOptions{}, metav1.ListOptions{}), cluster.ErrBlocked)
		for _, patchType := range []types.PatchType{types.MergePatchType, types.JSONPatchType} {
			options := metav1.PatchOptions{DryRun: []string{"All"}}
			_, err = maps.Patch(ctx, "example", patchType, []byte("{}"), options)
			require.ErrorIs(t, err, cluster.ErrBlocked)
			_, err = deployments.Patch(ctx, "example", patchType, []byte("{}"), options)
			require.ErrorIs(t, err, cluster.ErrBlocked)
		}
		_, err = resource.Create(ctx, obj, metav1.CreateOptions{})
		require.ErrorIs(t, err, cluster.ErrBlocked)
		_, err = resource.Update(ctx, obj, metav1.UpdateOptions{})
		require.ErrorIs(t, err, cluster.ErrBlocked)
		require.ErrorIs(t, resource.Delete(ctx, "example", metav1.DeleteOptions{}), cluster.ErrBlocked)
		_, err = resource.Patch(ctx, "example", types.MergePatchType, []byte("{}"), metav1.PatchOptions{})
		require.ErrorIs(t, err, cluster.ErrBlocked)
		_, err = resource.Apply(ctx, "example", obj, applyOptions)
		require.ErrorIs(t, err, cluster.ErrBlocked)
		_, err = secrets.Get(ctx, "example", metav1.GetOptions{})
		require.ErrorIs(t, err, cluster.ErrBlocked)
		_, err = secrets.List(ctx, metav1.ListOptions{})
		require.ErrorIs(t, err, cluster.ErrBlocked)
		_, err = secrets.Watch(ctx, metav1.ListOptions{})
		require.ErrorIs(t, err, cluster.ErrBlocked)
		_, err = secrets.Patch(ctx, "example", types.ApplyPatchType, []byte("apiVersion: v1\nkind: Secret\nmetadata:\n  name: example\n"), metav1.PatchOptions{DryRun: []string{"All"}, FieldManager: "kustomize-controller"})
		require.ErrorIs(t, err, cluster.ErrBlocked)
		for _, subresource := range []string{"exec", "attach", "portforward"} {
			req, err := http.NewRequestWithContext(ctx, "GET", host+"/api/v1/namespaces/test/pods/example/"+subresource, nil)
			require.NoError(t, err)
			req.Header.Set("Upgrade", "websocket")
			resp, err := httpClient.Do(req)
			if resp != nil {
				require.NoError(t, resp.Body.Close())
			}
			require.ErrorIs(t, err, cluster.ErrBlocked)
		}
	})
	mu.Lock()
	blockedCount := len(requests)
	mu.Unlock()
	require.Zero(t, blockedCount, "the rejected operations must never reach the server")

	applyOptions.DryRun = []string{"All"}
	_, err = resource.Apply(ctx, "example", obj, applyOptions)
	require.NoError(t, err)
	_, err = maps.Get(ctx, "example", metav1.GetOptions{})
	require.NoError(t, err)
	_, err = resource.List(ctx, metav1.ListOptions{})
	require.NoError(t, err)

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, requests, 3)
	require.Equal(t, request{"PATCH", "All", "application/apply-patch+yaml", "true", "kustomize-controller"}, requests[0])
	for _, got := range requests[1:] {
		require.Equal(t, "GET", got.method)
	}
}
