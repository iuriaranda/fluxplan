//go:build live

// Package live_test runs against the kind cluster that scripts/live-harness.sh
// creates and seeds. Run the harness with: bash scripts/live-harness.sh
package live_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/iuriaranda/fluxplan/internal/cluster"
	"github.com/stretchr/testify/require"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	applycorev1 "k8s.io/client-go/applyconfigurations/core/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

const (
	fixtureNamespace = "fixture"
	fixtureConfigMap = "settings"
	fieldManager     = "kustomize-controller"
	// policyMessage is the denial message of the admission policy in testdata/identity.yaml.
	policyMessage = "the fluxplan CI identity may only send dry-run requests"
)

// readerKubeconfig is the test identity's kubeconfig written by the harness.
func readerKubeconfig(t *testing.T) string {
	t.Helper()
	path := os.Getenv("FLUXPLAN_LIVE_KUBECONFIG")
	require.NotEmpty(t, path, "FLUXPLAN_LIVE_KUBECONFIG is not set; run bash scripts/live-harness.sh")
	return path
}

// guarded returns a client whose transport goes through fluxplan's dry-run-only guard.
func guarded(t *testing.T) (*kubernetes.Clientset, *rest.Config) {
	t.Helper()
	config, _, err := cluster.NewConfig(readerKubeconfig(t), 30*time.Second)
	require.NoError(t, err)
	client, err := kubernetes.NewForConfig(config)
	require.NoError(t, err)
	return client, config
}

// unguarded returns a client for the same identity without fluxplan's guard,
// so a write reaches the cluster and the cluster's own denial can be observed.
// It refuses to return a client unless the kubeconfig is the harness's reader
// file: the harness context and cluster, a loopback server, and the test
// identity according to a SelfSubjectReview.
func unguarded(t *testing.T) *kubernetes.Clientset {
	t.Helper()
	path := readerKubeconfig(t)
	raw, err := loadKubeconfig(path)
	require.NoError(t, err)
	require.NoError(t, checkKubeconfig(raw), "FLUXPLAN_LIVE_KUBECONFIG must be the harness's reader file")
	config, err := clientcmd.BuildConfigFromFlags("", path)
	require.NoError(t, err)
	client, err := kubernetes.NewForConfig(config)
	require.NoError(t, err)
	review, err := client.AuthenticationV1().SelfSubjectReviews().Create(t.Context(), &authenticationv1.SelfSubjectReview{}, metav1.CreateOptions{})
	require.NoError(t, err)
	require.NoError(t, checkUsername(review.Status.UserInfo.Username), "FLUXPLAN_LIVE_KUBECONFIG must be the harness's reader file")
	return client
}

func settings(mode string) *applycorev1.ConfigMapApplyConfiguration {
	return applycorev1.ConfigMap(fixtureConfigMap, fixtureNamespace).WithData(map[string]string{"mode": mode})
}

// readBase reads the seeded ConfigMap through the guard.
func readBase(t *testing.T, client *kubernetes.Clientset) *corev1.ConfigMap {
	t.Helper()
	cm, err := client.CoreV1().ConfigMaps(fixtureNamespace).Get(t.Context(), fixtureConfigMap, metav1.GetOptions{})
	require.NoError(t, err)
	return cm
}

func TestLiveReadsTheSeededBaseThroughTheGuard(t *testing.T) {
	client, _ := guarded(t)
	cm := readBase(t, client)
	require.Equal(t, "base", cm.Data["mode"])
	require.Equal(t, "apps", cm.Labels["kustomize.toolkit.fluxcd.io/name"], "Flux must have applied the fixture")
}

func TestLiveFluxInventoryListsTheBase(t *testing.T) {
	_, config := guarded(t)
	client, err := dynamic.NewForConfig(config)
	require.NoError(t, err)
	kustomizations := schema.GroupVersionResource{Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Resource: "kustomizations"}
	ks, err := client.Resource(kustomizations).Namespace("flux-system").Get(t.Context(), "apps", metav1.GetOptions{})
	require.NoError(t, err)

	ocirepositories := schema.GroupVersionResource{Group: "source.toolkit.fluxcd.io", Version: "v1", Resource: "ocirepositories"}
	source, err := client.Resource(ocirepositories).Namespace("flux-system").Get(t.Context(), "fixture", metav1.GetOptions{})
	require.NoError(t, err)
	commit, _, err := unstructured.NestedString(source.Object, "status", "artifact", "metadata", "org.opencontainers.image.revision")
	require.NoError(t, err)
	require.Equal(t, os.Getenv("FLUXPLAN_LIVE_BASE_REVISION"), commit, "the artifact must carry the base commit")
	artifact, _, err := unstructured.NestedString(source.Object, "status", "artifact", "revision")
	require.NoError(t, err)
	applied, _, err := unstructured.NestedString(ks.Object, "status", "lastAppliedRevision")
	require.NoError(t, err)
	require.NotEmpty(t, applied)
	require.Equal(t, artifact, applied, "Flux must have applied the base artifact")

	entries, _, err := unstructured.NestedSlice(ks.Object, "status", "inventory", "entries")
	require.NoError(t, err)
	var ids []string
	for _, entry := range entries {
		id, _ := entry.(map[string]any)["id"].(string)
		ids = append(ids, id)
	}
	require.ElementsMatch(t, []string{"_fixture__Namespace", "fixture_settings__ConfigMap", "fixture_web_apps_Deployment", "fixture_credentials__Secret", "fixture_obsolete__ConfigMap"}, ids)
}

func TestLiveListsCRDsWithSchemasThroughTheGuard(t *testing.T) {
	client, _, err := cluster.NewClient(readerKubeconfig(t), 30*time.Second)
	require.NoError(t, err)
	crds, err := client.CustomResourceDefinitions(t.Context())
	require.NoError(t, err)
	byName := map[string]cluster.CRD{}
	for _, crd := range crds {
		byName[crd.Name] = crd
	}
	crd, ok := byName["kustomizations.kustomize.toolkit.fluxcd.io"]
	require.True(t, ok, "Flux installs its CRDs in the harness")
	require.Equal(t, "Kustomization", crd.Kind)
	require.Equal(t, "kustomize.toolkit.fluxcd.io", crd.Group)
	require.NotEmpty(t, crd.Versions)
	for _, version := range crd.Versions {
		require.Contains(t, version.Schema, "properties", "version %s must carry its schema", version.Name)
	}
}

func TestLiveDryRunApplyThroughTheGuard(t *testing.T) {
	client, _ := guarded(t)
	result, err := client.CoreV1().ConfigMaps(fixtureNamespace).Apply(t.Context(), settings("head"),
		metav1.ApplyOptions{FieldManager: fieldManager, Force: true, DryRun: []string{metav1.DryRunAll}})
	require.NoError(t, err)
	require.Equal(t, "head", result.Data["mode"], "the dry run returns the object the server would store")
	require.Equal(t, "base", readBase(t, client).Data["mode"], "a dry run must not change the live object")
}

func TestLiveWriteIsDeniedForTheTestIdentity(t *testing.T) {
	client, _ := guarded(t)
	apply := metav1.ApplyOptions{FieldManager: fieldManager, Force: true}

	t.Run("blocked by the guard", func(t *testing.T) {
		_, err := client.CoreV1().ConfigMaps(fixtureNamespace).Apply(t.Context(), settings("written"), apply)
		require.ErrorIs(t, err, cluster.ErrBlocked)
		_, err = client.CoreV1().Secrets(fixtureNamespace).List(t.Context(), metav1.ListOptions{})
		require.ErrorIs(t, err, cluster.ErrBlocked)
	})

	t.Run("denied by the cluster", func(t *testing.T) {
		raw := unguarded(t)
		// If a write is unexpectedly accepted, remove what it left behind
		// through the harness's admin kubeconfig, once that file is shown to
		// name the reader's own loopback server.
		accepted := false
		t.Cleanup(func() {
			if accepted {
				deleteWritten(t)
			}
		})
		_, err := raw.CoreV1().ConfigMaps(fixtureNamespace).Apply(t.Context(), settings("written"), apply)
		accepted = accepted || err == nil
		require.True(t, apierrors.IsForbidden(err), "apply: want Forbidden, got %v", err)
		require.ErrorContains(t, err, policyMessage, "the dry-run-only policy must deny the apply")
		_, err = raw.CoreV1().ConfigMaps(fixtureNamespace).Create(t.Context(),
			&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "written"}}, metav1.CreateOptions{})
		accepted = accepted || err == nil
		require.True(t, apierrors.IsForbidden(err), "create: want Forbidden, got %v", err)
		require.ErrorContains(t, err, policyMessage, "the dry-run-only policy must deny the create")
		err = raw.CoreV1().ConfigMaps(fixtureNamespace).Delete(t.Context(), fixtureConfigMap, metav1.DeleteOptions{})
		require.True(t, apierrors.IsForbidden(err), "delete: want Forbidden, got %v", err)
		_, err = raw.CoreV1().Secrets(fixtureNamespace).List(t.Context(), metav1.ListOptions{})
		require.True(t, apierrors.IsForbidden(err), "secrets: want Forbidden, got %v", err)
	})

	require.Equal(t, "base", readBase(t, client).Data["mode"], "no write may change the live object")
}

// deleteWritten removes the ConfigMap a test write left behind, but only
// through an admin kubeconfig whose server is the reader's loopback server.
func deleteWritten(t *testing.T) {
	t.Helper()
	admin, err := loadKubeconfig(adminKubeconfig(t))
	if err != nil {
		t.Errorf("cleanup: %v", err)
		return
	}
	reader, err := loadKubeconfig(readerKubeconfig(t))
	if err != nil {
		t.Errorf("cleanup: %v", err)
		return
	}
	if err := checkAdminKubeconfig(admin, reader); err != nil {
		t.Errorf("cleanup refused: %v", err)
		return
	}
	config, err := clientcmd.BuildConfigFromFlags("", adminKubeconfig(t))
	if err != nil {
		t.Errorf("cleanup: %v", err)
		return
	}
	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		t.Errorf("cleanup: %v", err)
		return
	}
	err = client.CoreV1().ConfigMaps(fixtureNamespace).Delete(context.Background(), "written", metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		t.Errorf("cleanup written: %v", err)
	}
}
