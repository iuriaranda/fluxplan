package cli

import (
	"errors"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/managedfields"
	"k8s.io/client-go/applyconfigurations"
	"k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/structured-merge-diff/v7/fieldpath"
	"sigs.k8s.io/structured-merge-diff/v7/merge"
	"sigs.k8s.io/structured-merge-diff/v7/typed"
)

// Default post-dry-run cleanup in kustomize-controller:
// https://github.com/fluxcd/kustomize-controller/blob/55319701487ac46a6056ce7bac8d91aab7bca672/internal/controller/kustomization_controller.go
func reclaimedEntry(e metav1.ManagedFieldsEntry) bool {
	if e.Subresource != "" {
		return false
	}
	switch e.Operation {
	case metav1.ManagedFieldsOperationApply:
		return e.Manager == "kubectl"
	case metav1.ManagedFieldsOperationUpdate:
		return e.Manager == "kubectl" || e.Manager == "before-first-apply" || e.Manager == liveFieldManager
	}
	return false
}

// All inputs and field sets must describe this exact API version.
type comparisonVersion fieldpath.APIVersion

func (v comparisonVersion) Convert(obj *typed.TypedValue, version fieldpath.APIVersion) (*typed.TypedValue, error) {
	if version != fieldpath.APIVersion(v) {
		return nil, errors.New("incompatible field set version")
	}
	return obj, nil
}
func (comparisonVersion) IsMissingVersionError(error) bool { return false }

// reclaimedComparison runs the structured-merge prune locally on the server's
// prediction. Git-declared fields and changes introduced by admission remain
// owned in this comparison, preserving their server-returned values.
func reclaimedComparison(current, desired *unstructured.Unstructured, after map[string]any) map[string]any {
	reclaim, keep := fieldpath.NewSet(), fieldpath.NewSet()
	version := fieldpath.APIVersion(current.GetAPIVersion())
	status := fieldpath.NewSet(fieldpath.MakePathOrDie("status"))
	for _, e := range current.GetManagedFields() {
		if e.APIVersion != string(version) || e.FieldsType != "FieldsV1" || e.FieldsV1 == nil {
			return after
		}
		fields := fieldpath.NewSet()
		if err := fields.FromJSON(e.FieldsV1.GetRawReader()); err != nil {
			return after
		}
		fields = fields.RecursiveDifference(status)
		if reclaimedEntry(e) {
			reclaim = reclaim.Union(fields)
		} else {
			keep = keep.Union(fields)
		}
	}
	if reclaim.Empty() {
		return after
	}
	var converter managedfields.TypeConverter
	if scheme.Scheme.Recognizes(current.GroupVersionKind()) {
		converter = applyconfigurations.NewTypeConverter(scheme.Scheme)
	} else {
		converter = managedfields.NewDeducedTypeConverter()
	}
	liveObject := withoutStatus(current)
	liveObject.SetManagedFields(nil)
	live, err := converter.ObjectToTyped(liveObject)
	if err != nil {
		return after
	}
	declared, err := converter.ObjectToTyped(desired)
	if err != nil {
		return after
	}
	prediction := &unstructured.Unstructured{Object: after}
	prediction.SetManagedFields(nil)
	predicted, err := converter.ObjectToTyped(prediction)
	if err != nil {
		return after
	}
	actual, err := live.ToFieldSet()
	if err != nil {
		return after
	}
	// Decline to infer list topology (or convert historical field paths)
	// when the local schema cannot account for the recorded ownership.
	actual = actual.EnsureNamedFieldsAreMembers(live.Schema(), live.TypeRef())
	if !reclaim.Union(keep).Difference(actual).Empty() {
		return after
	}
	git, err := declared.ToFieldSet()
	if err != nil {
		return after
	}
	delta, err := live.Compare(predicted)
	if err != nil {
		return after
	}
	keep = keep.Union(git).Union(delta.Added).Union(delta.Modified)
	managers := fieldpath.ManagedFields{
		"reclaimed": fieldpath.NewVersionedSet(reclaim, version, true),
		"retained":  fieldpath.NewVersionedSet(keep, version, false),
	}
	// The empty apply relinquishes just the reclaimed manager's previous set.
	updater := merge.UpdaterBuilder{Converter: comparisonVersion(version)}
	adjusted, _, err := updater.BuildUpdater().Apply(predicted, predicted.Empty(), version, managers, "reclaimed", false)
	if err != nil || adjusted == nil {
		return after
	}
	result, ok := adjusted.AsValue().Unstructured().(map[string]any)
	if !ok {
		return after
	}
	return result
}
