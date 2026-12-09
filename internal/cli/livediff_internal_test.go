package cli

import (
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestKeepOfflineRowsLeavesOnlyDeletionsToTheBaseComparison(t *testing.T) {
	helm := owner{Kind: "HelmRelease", Namespace: "flux-system", Name: "chart"}
	ks := owner{Kind: "Kustomization", Namespace: "flux-system", Name: "apps"}
	r := &report{
		Changes: []change{
			{Action: changed, Kind: "ConfigMap", Name: "a", Owner: ks},
			{Action: created, Kind: "ConfigMap", Name: "b", Owner: ks},
			{Action: deleted, Kind: "ConfigMap", Name: "c", Owner: ks},
			{Action: changed, Kind: "ConfigMap", Name: "d", Owner: helm},
			{Action: deleted, Kind: "ConfigMap", Name: "e", Owner: helm},
		},
		rolloutOnly: []change{{Kind: "Deployment", Name: "f", Owner: ks}, {Kind: "Deployment", Name: "g", Owner: helm}},
	}
	keepOfflineRows(r, nil)
	var names []string
	for _, row := range r.Changes {
		names = append(names, row.Name)
	}
	require.Equal(t, []string{"c", "e"}, names)
	require.Empty(t, r.rolloutOnly, "the live diff covers every rollout candidate")
}

func managed(manager, operation string) metav1.ManagedFieldsEntry {
	return metav1.ManagedFieldsEntry{Manager: manager, Operation: metav1.ManagedFieldsOperationType(operation)}
}

func liveWith(entries ...metav1.ManagedFieldsEntry) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "x"}}}
	obj.SetManagedFields(entries)
	return obj
}

func TestHelmMethodIsInferredFromHelmControllersManagedFields(t *testing.T) {
	for _, tt := range []struct {
		name string
		live []*unstructured.Unstructured
		want helmMethod
	}{
		{"no live object", nil, methodNew},
		{"apply entry", []*unstructured.Unstructured{liveWith(managed("helm-controller", "Apply"))}, methodServerSide},
		{"update entry", []*unstructured.Unstructured{liveWith(managed("helm-controller", "Update"))}, methodClientSide},
		{"update left over next to apply", []*unstructured.Unstructured{liveWith(managed("helm-controller", "Update"), managed("helm-controller", "Apply"))}, methodServerSide},
		{"one object without an apply entry", []*unstructured.Unstructured{liveWith(managed("helm-controller", "Apply")), liveWith(managed("helm-controller", "Update"))}, methodClientSide},
		{"another manager only", []*unstructured.Unstructured{liveWith(managed("kustomize-controller", "Apply"), managed("kubectl", "Update"))}, methodUnknown},
		{"objects helm does not manage are ignored", []*unstructured.Unstructured{liveWith(managed("helm-controller", "Apply")), liveWith(managed("kubectl", "Update"))}, methodServerSide},
		{"no entries", []*unstructured.Unstructured{liveWith()}, methodUnknown},
	} {
		require.Equal(t, tt.want, inferHelmMethod(tt.live, "", false), tt.name)
	}
}

func TestHelmMethodHonoursTheUpgradeSetting(t *testing.T) {
	apply := []*unstructured.Unstructured{liveWith(managed("helm-controller", "Apply"))}
	for _, tt := range []struct {
		name         string
		live         []*unstructured.Unstructured
		setting      string
		lookupFailed bool
		want         helmMethod
	}{
		{"disabled forces client-side over an apply entry", apply, "disabled", false, methodClientSide},
		{"enabled keeps server-side", apply, "enabled", false, methodServerSide},
		{"auto keeps server-side", apply, "auto", false, methodServerSide},
		{"disabled with nothing live is still new", nil, "disabled", false, methodNew},
		{"a failed lookup with nothing live is unknown, not new", nil, "", true, methodUnknown},
		{"a failed lookup next to a live object keeps what the live object says", apply, "", true, methodServerSide},
	} {
		require.Equal(t, tt.want, inferHelmMethod(tt.live, tt.setting, tt.lookupFailed), tt.name)
	}
}

func TestHelmMethodIgnoresSubresourceEntries(t *testing.T) {
	status := managed("helm-controller", "Apply")
	status.Subresource = "status"
	require.Equal(t, methodClientSide, inferHelmMethod([]*unstructured.Unstructured{liveWith(managed("helm-controller", "Update"), status)}, "", false))
	require.Equal(t, methodUnknown, inferHelmMethod([]*unstructured.Unstructured{liveWith(status)}, "", false))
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
