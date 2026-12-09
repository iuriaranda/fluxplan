package cli

import (
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestKeepOfflineRowsLeavesDeletionsAndHelmReleaseRowsToTheBaseComparison(t *testing.T) {
	helm := owner{Kind: "HelmRelease", Namespace: "flux-system", Name: "chart"}
	ks := owner{Kind: "Kustomization", Namespace: "flux-system", Name: "apps"}
	r := &report{
		Changes: []change{
			{Action: changed, Kind: "ConfigMap", Name: "a", Owner: ks},
			{Action: created, Kind: "ConfigMap", Name: "b", Owner: ks},
			{Action: deleted, Kind: "ConfigMap", Name: "c", Owner: ks},
			{Action: changed, Kind: "ConfigMap", Name: "d", Owner: helm},
		},
		rolloutOnly: []change{{Kind: "Deployment", Name: "e", Owner: ks}, {Kind: "Deployment", Name: "f", Owner: helm}},
	}
	keepOfflineRows(r, nil)
	var names []string
	for _, row := range r.Changes {
		names = append(names, row.Name)
	}
	require.Equal(t, []string{"c", "d"}, names)
	require.Len(t, r.rolloutOnly, 1)
	require.Equal(t, "f", r.rolloutOnly[0].Name)
}

func TestOmittedNamesTheKindsThatNeverReachTheCluster(t *testing.T) {
	for _, tt := range []struct {
		apiVersion, kind string
		want             omission
	}{
		{"v1", "Secret", omitSecret},
		{"v1", "ConfigMap", compare},
		{"example.test/v1", "Secret", compare},
		{"rbac.authorization.k8s.io/v1", "Role", omitRBAC},
		{"rbac.authorization.k8s.io/v1", "ClusterRoleBinding", omitRBAC},
		{"admissionregistration.k8s.io/v1", "ValidatingAdmissionPolicy", omitPolicy},
		{"admissionregistration.k8s.io/v1beta1", "MutatingAdmissionPolicyBinding", omitPolicy},
		{"admissionregistration.k8s.io/v1", "ValidatingWebhookConfiguration", compare},
		{"apps/v1", "Deployment", compare},
	} {
		require.Equal(t, tt.want, omitted(tt.apiVersion, tt.kind), "%s %s", tt.apiVersion, tt.kind)
	}
}

func TestKeepOfflineRowsDropsADeletionOfAnObjectTheHeadStillRenders(t *testing.T) {
	ks := owner{Kind: "Kustomization", Namespace: "flux-system", Name: "legacy"}
	configMap := func(namespace, name string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
			"metadata": map[string]any{"namespace": namespace, "name": name}}}
	}
	r := &report{Changes: []change{
		{Action: deleted, APIVersion: "v1", Kind: "ConfigMap", Namespace: "fixture", Name: "moved", Owner: ks},
		{Action: deleted, APIVersion: "v1", Kind: "ConfigMap", Namespace: "fixture", Name: "gone", Owner: ks},
		{Action: deleted, APIVersion: "v1", Kind: "ConfigMap", Namespace: "other", Name: "moved", Owner: ks},
	}}
	keepOfflineRows(r, []*unstructured.Unstructured{configMap("fixture", "moved")})
	var kept []string
	for _, row := range r.Changes {
		kept = append(kept, row.Namespace+"/"+row.Name)
	}
	require.Equal(t, []string{"fixture/gone", "other/moved"}, kept)
}
