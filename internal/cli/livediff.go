package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/iuriaranda/fluxplan/internal/cluster"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const (
	// liveFieldManager is the field manager kustomize-controller applies as.
	// Applying as the same manager lets the dry run drop fields that the
	// controller applied before and the render no longer has.
	liveFieldManager = "kustomize-controller"
	// helmFieldManager is the field manager helm-controller applies as. With
	// server-side apply it is the manager of the Apply entry, with client-side
	// apply the manager of an Update entry.
	helmFieldManager = "helm-controller"
	liveDiffWorkers  = 8
	liveBuildLimit   = 256 << 20
	maxLiveFailures  = 10
)

var liveDiffTimeout = 5 * time.Minute

// liveAPI is the part of the guarded cluster client that the live diff uses.
type liveAPI interface {
	IsClusterScoped(schema.GroupVersionKind) bool
	Get(ctx context.Context, obj *unstructured.Unstructured) (*unstructured.Unstructured, error)
	DryRunApply(ctx context.Context, obj *unstructured.Unstructured, manager string) (*unstructured.Unstructured, error)
	Inventories(ctx context.Context) ([]cluster.Inventory, error)
}

var _ liveAPI = (*cluster.Client)(nil)

type liveFailure struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Reason    string `json:"reason"`
}

// liveDiffReport counts what the live diff did with the rendered objects.
type liveDiffReport struct {
	Compared      int           `json:"compared"`
	Unchanged     int           `json:"unchanged"`
	OmittedRBAC   int           `json:"omittedRbac"`
	OmittedPolicy int           `json:"omittedPolicy"`
	Releases      []liveRelease `json:"releases,omitempty"`
	NotApplied    int           `json:"notApplied"`
	DeletedRBAC   int           `json:"deletedRbac"`
	DeletedPolicy int           `json:"deletedPolicy"`
	Unreadable    int           `json:"inventoryUnreadable"`
	// DeletionsFromInventories is true when the deletions and Secret rows
	// come from the Flux inventories. Otherwise DeletionsUnavailable says why
	// they could not be read.
	DeletionsFromInventories bool   `json:"deletionsFromInventories"`
	DeletionsUnavailable     string `json:"deletionsUnavailable,omitempty"`
	// NoFluxOwner is true when the head renders no Flux owner, so there was
	// no inventory to compare.
	NoFluxOwner bool `json:"noFluxOwner,omitempty"`
	// NoInventory lists the owners that record no inventory, NoInventoryTotal
	// how many there are. Nothing is known about what they applied.
	NoInventory      []ownerRef `json:"noInventory,omitempty"`
	NoInventoryTotal int        `json:"noInventoryTotal,omitempty"`
	// HeldBack lists the objects that the head no longer renders and that
	// Flux keeps: a suspended owner, prune off, or an opt-out on the object.
	HeldBack      []heldBackObject `json:"heldBack,omitempty"`
	HeldBackTotal int              `json:"heldBackTotal,omitempty"`
	// OptOutUnchecked counts the deleted objects whose opt-out was not looked up.
	OptOutUnchecked int           `json:"optOutUnchecked,omitempty"`
	Failed          []liveFailure `json:"failed,omitempty"`
	// offlineBase is set when the base comparison supplies deletions that
	// the inventories do not.
	offlineBase bool
	// HelmHooks counts the Helm hook objects that are not compared. helm-controller
	// does not apply them: Helm creates them per event and usually deletes them.
	HelmHooks int `json:"helmHooks,omitempty"`
}

// helmMethod is how helm-controller applies a release.
type helmMethod string

const (
	methodNew        helmMethod = "new"
	methodServerSide helmMethod = "server-side"
	methodClientSide helmMethod = "client-side"
	methodUnknown    helmMethod = "unknown"
)

// liveRelease records how a HelmRelease's live diff was computed. A release
// that applies client-side, or whose method cannot be determined, has an
// approximate diff.
type liveRelease struct {
	Namespace   string     `json:"namespace"`
	Name        string     `json:"name"`
	Method      helmMethod `json:"method"`
	Approximate bool       `json:"approximate"`

	// changed counts the release's rows, so the warning covers only a release
	// that shows something.
	changed int
}

// inferHelmMethod reads how helm-controller applied a release from the
// managed fields of its live objects. Helm records the method in Secrets that
// the CI identity cannot read. An Apply entry for helm-controller means
// server-side apply and an Update entry means client-side apply. An Update
// entry left next to an Apply entry is from before a release moved to
// server-side apply, so Apply wins within an object. One object that
// helm-controller only updated makes the release client-side.
//
// serverSideApply is the rendered HelmRelease's spec.upgrade.serverSideApply.
// helm-controller reads the last release's method only for auto, and applies
// client-side when it is disabled. lookupFailed is set when reading one of the
// release's objects failed for a reason other than not found: with nothing
// else live that says nothing about the release, so it is not new.
func inferHelmMethod(live []*unstructured.Unstructured, serverSideApply string, lookupFailed bool) helmMethod {
	if len(live) == 0 {
		if lookupFailed {
			return methodUnknown
		}
		return methodNew
	}
	managed, serverSide := 0, 0
	for _, obj := range live {
		var applied, updated bool
		for _, entry := range obj.GetManagedFields() {
			if entry.Manager != helmFieldManager || entry.Subresource != "" {
				continue
			}
			switch entry.Operation {
			case metav1.ManagedFieldsOperationApply:
				applied = true
			case metav1.ManagedFieldsOperationUpdate:
				updated = true
			}
		}
		if applied || updated {
			managed++
		}
		if applied {
			serverSide++
		}
	}
	switch {
	case serverSideApply == "disabled":
		return methodClientSide
	case managed == 0:
		return methodUnknown
	case serverSide == managed:
		return methodServerSide
	default:
		return methodClientSide
	}
}

type liveBuildError struct{ Reason string }

func (e *liveBuildError) Error() string { return e.Reason }

type omission int

const (
	compare omission = iota
	omitSecret
	omitRBAC
	omitPolicy
)

// omitted names the kinds that never reach the cluster. Secrets must not be
// read or sent. A server-side dry run of RBAC objects needs escalate and bind,
// and the CI identity has neither. Admission policies are what denies live
// writes, so they are not applied to a cluster either.
func omitted(apiVersion, kind string) omission { return omittedKind(groupOf(apiVersion), kind) }

func omittedKind(group, kind string) omission {
	switch {
	case group == "" && kind == "Secret":
		return omitSecret
	case group == "rbac.authorization.k8s.io" && slices.Contains([]string{"Role", "ClusterRole", "RoleBinding", "ClusterRoleBinding"}, kind):
		return omitRBAC
	case group == "admissionregistration.k8s.io" && slices.Contains([]string{
		"ValidatingAdmissionPolicy", "ValidatingAdmissionPolicyBinding", "MutatingAdmissionPolicy", "MutatingAdmissionPolicyBinding"}, kind):
		return omitPolicy
	}
	return compare
}

// readRenderedObjects reads the objects flate renders for path. A Secret is
// dropped as it is decoded, so its content is not kept or sent anywhere.
func readRenderedObjects(binary, path string, restrictEgress bool, env, supply []string) ([]*unstructured.Unstructured, error) {
	cmd := flateCommand(binary, env, restrictEgress, supply, "build", "-p", path, "-o", "json", "--skip-kinds=Secret,CustomResourceDefinition")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, &liveBuildError{"could not start flate"}
	}
	if err := cmd.Start(); err != nil {
		return nil, &liveBuildError{"could not start flate"}
	}
	input := &io.LimitedReader{R: stdout, N: liveBuildLimit}
	objects, readErr := decodeRenderedObjects(input)
	if input.N == 0 || readErr != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if input.N == 0 {
			return nil, &liveBuildError{"flate output exceeded the live diff limit"}
		}
		return nil, &liveBuildError{"flate output was not a list of objects"}
	}
	_, _ = io.Copy(io.Discard, stdout)
	if err := cmd.Wait(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return nil, &liveBuildError{fmt.Sprintf("flate exited with status %d", exitErr.ExitCode())}
		}
		return nil, &liveBuildError{"could not finish flate"}
	}
	return objects, nil
}

func decodeRenderedObjects(input io.Reader) ([]*unstructured.Unstructured, error) {
	dec := json.NewDecoder(input)
	token, err := dec.Token()
	if errors.Is(err, io.EOF) {
		return nil, nil
	}
	if err != nil || token != json.Delim('[') {
		return nil, errors.New("not a list")
	}
	var objects []*unstructured.Unstructured
	for dec.More() {
		var doc map[string]any
		if err := dec.Decode(&doc); err != nil {
			return nil, errors.New("not an object")
		}
		obj := &unstructured.Unstructured{Object: doc}
		if obj.GetKind() == "" || obj.GetName() == "" || obj.GetAPIVersion() == "" {
			return nil, errors.New("not a Kubernetes object")
		}
		if omitted(obj.GetAPIVersion(), obj.GetKind()) == omitSecret {
			continue
		}
		objects = append(objects, obj)
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	return objects, nil
}

type liveOutcome struct {
	notApplied  bool
	row         *change
	unchanged   bool
	failure     *liveFailure
	rolloutOnly *change
}

type liveJob struct {
	obj        *unstructured.Unstructured
	owner      owner
	current    *unstructured.Unstructured
	getErr     error
	missingCRD bool
}

func (j *liveJob) manager() string {
	if j.owner.Kind == "HelmRelease" {
		return helmFieldManager
	}
	return liveFieldManager
}

// forEach runs fn for every index with a bounded number of workers.
func forEach(n int, fn func(i int)) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, liveDiffWorkers)
	for i := range n {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			fn(i)
		}()
	}
	wg.Wait()
}

// liveChanges compares the rendered objects with the cluster. It sends each
// object to the API server as a forced server-side dry-run apply and diffs the
// object that comes back, which carries the server's defaults, against the live
// object. Objects of a Kustomization apply as kustomize-controller and objects
// of a HelmRelease as helm-controller.
//
// A release that helm-controller applies client-side cannot be reproduced, since
// Helm's three-way merge needs the previous release manifest from a Secret. Its
// objects still go through the same dry run, which keeps every field that the
// render does not set, so a field the chart removed stays live and shows as
// unchanged. Those rows are marked approximate, and so are those of a release
// whose method cannot be determined.
func liveChanges(ctx context.Context, api liveAPI, rendered []*unstructured.Unstructured, missing map[schema.GroupVersionKind]bool) ([]change, []change, liveDiffReport) {
	var info liveDiffReport
	var jobs []*liveJob
	for _, obj := range rendered {
		if omitted(obj.GetAPIVersion(), obj.GetKind()) == omitSecret {
			continue
		}
		if _, hook := obj.GetAnnotations()["helm.sh/hook"]; hook {
			info.HelmHooks++
			continue
		}
		switch omitted(obj.GetAPIVersion(), obj.GetKind()) {
		case omitRBAC:
			info.OmittedRBAC++
			continue
		case omitPolicy:
			info.OmittedPolicy++
			continue
		}
		own := secretOwner(obj.GetLabels())
		if m := fluxMarkers(obj); own.Kind != "HelmRelease" && (m.reconcileDisabled || m.ssa == "Ignore") {
			info.NotApplied++
			continue
		}
		if own.Kind == "" {
			own.Kind = "Kustomization"
		}
		jobs = append(jobs, &liveJob{obj: obj, owner: own})
	}

	forEach(len(jobs), func(i int) {
		job := jobs[i]
		job.current, job.getErr = api.Get(ctx, withoutStatus(job.obj))
		job.missingCRD = errors.Is(job.getErr, cluster.ErrNoSuchKind) && missing[job.obj.GroupVersionKind()]
	})

	type releaseKey struct{ namespace, name string }
	existing := map[releaseKey][]*unstructured.Unstructured{}
	lookupFailed := map[releaseKey]bool{}
	upgradeSSA := map[releaseKey]string{}
	for _, obj := range rendered {
		if obj.GetKind() == "HelmRelease" && strings.HasPrefix(obj.GetAPIVersion(), "helm.toolkit.fluxcd.io/") {
			setting, _, _ := unstructured.NestedString(obj.Object, "spec", "upgrade", "serverSideApply")
			upgradeSSA[releaseKey{obj.GetNamespace(), obj.GetName()}] = setting
		}
	}
	var order []releaseKey
	for _, job := range jobs {
		if job.owner.Kind != "HelmRelease" {
			continue
		}
		key := releaseKey{job.owner.Namespace, job.owner.Name}
		if _, seen := existing[key]; !seen {
			order = append(order, key)
			existing[key] = nil
		}
		if job.getErr == nil {
			existing[key] = append(existing[key], job.current)
		} else if !cluster.IsNotFound(job.getErr) {
			lookupFailed[key] = true
		}
	}
	approximate := map[releaseKey]bool{}
	for _, key := range order {
		method := inferHelmMethod(existing[key], upgradeSSA[key], lookupFailed[key])
		approximate[key] = method == methodClientSide || method == methodUnknown
		info.Releases = append(info.Releases, liveRelease{Namespace: key.namespace, Name: key.name, Method: method, Approximate: approximate[key]})
	}
	slices.SortFunc(info.Releases, func(a, b liveRelease) int {
		return cmp.Or(cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Name, b.Name))
	})

	outcomes := make([]liveOutcome, len(jobs))
	forEach(len(jobs), func(i int) {
		job := jobs[i]
		if job.owner.Kind == "HelmRelease" {
			job.owner.Approximate = approximate[releaseKey{job.owner.Namespace, job.owner.Name}]
		}
		outcomes[i] = compareLive(ctx, api, job)
	})

	var rows, rolloutOnly []change
	var skipped int
	rowsOf := map[releaseKey]int{}
	for _, outcome := range outcomes {
		if outcome.notApplied {
			skipped++
		}
		switch {
		case outcome.notApplied:
			info.NotApplied++
		case outcome.failure != nil:
			info.Failed = append(info.Failed, *outcome.failure)
		case outcome.row != nil:
			rows = append(rows, *outcome.row)
			if outcome.row.Owner.Kind == "HelmRelease" {
				rowsOf[releaseKey{outcome.row.Owner.Namespace, outcome.row.Owner.Name}]++
			}
		case outcome.rolloutOnly != nil:
			info.Unchanged++
			rolloutOnly = append(rolloutOnly, *outcome.rolloutOnly)
		default:
			info.Unchanged++
		}
	}
	for i := range info.Releases {
		info.Releases[i].changed = rowsOf[releaseKey{info.Releases[i].Namespace, info.Releases[i].Name}]
	}
	info.Compared = len(jobs) - skipped
	slices.SortFunc(info.Failed, func(a, b liveFailure) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Name, b.Name))
	})
	return rows, rolloutOnly, info
}

func withoutStatus(obj *unstructured.Unstructured) *unstructured.Unstructured {
	clean := obj.DeepCopy()
	unstructured.RemoveNestedField(clean.Object, "status")
	return clean
}

func compareLive(ctx context.Context, api liveAPI, job *liveJob) liveOutcome {
	apply := withoutStatus(job.obj)
	fail := func(err error) liveOutcome {
		return liveOutcome{failure: &liveFailure{Kind: apply.GetKind(), Namespace: apply.GetNamespace(), Name: apply.GetName(), Reason: cluster.Reason(err)}}
	}
	row := change{
		Source:     sourceLive,
		APIVersion: apply.GetAPIVersion(), Kind: apply.GetKind(), Namespace: apply.GetNamespace(), Name: apply.GetName(),
		Owner: job.owner, Edits: []edit{},
	}

	current, err := job.current, job.getErr
	if err != nil && !cluster.IsNotFound(err) {
		outcome := fail(err)
		if job.missingCRD {
			outcome.failure.Reason = "the CRD is not installed"
		}
		return outcome
	}
	if err == nil && job.owner.Kind != "HelmRelease" && fluxMarkers(job.obj).ssa == "IfNotPresent" {
		return liveOutcome{notApplied: true}
	}
	if err == nil && job.owner.Kind == "HelmRelease" {
		carryHelmMetadata(apply, current)
	}
	result, applyErr := api.DryRunApply(ctx, apply, job.manager())
	if cluster.IsNotFound(err) {
		// A new object. Its namespace can be new too, and then the server has
		// nothing to apply it to, so the render itself is what gets created.
		stored := apply
		switch {
		case applyErr == nil:
			stored = result
		case !cluster.IsNotFound(applyErr):
			return fail(applyErr)
		}
		manifest := withoutStatus(stored).Object
		row.Action, row.WhatChanged, row.manifest = created, "added", strip(manifest)
		if isWorkload(row) {
			row.workload = &workloadPair{nil, cloneObject(manifest)}
		}
		if capacityKind(row) || storageKind(row) {
			row.capacityPair = &workloadPair{nil, manifest}
		}
		return liveOutcome{row: &row}
	}
	if applyErr != nil {
		return fail(applyErr)
	}

	before, after := withoutStatus(current).Object, withoutStatus(result).Object
	if job.owner.Kind == "Kustomization" && fluxMarkers(apply).ssa != "Merge" && fluxMarkers(current).ssa != "Merge" {
		after = reclaimedComparison(current, apply, after)
	}
	if isWorkload(row) {
		row.workload = &workloadPair{cloneObject(before), cloneObject(after)}
	}
	row.Action = changed
	row.Edits = edits(strip(before), strip(after), "")
	if len(row.Edits) == 0 {
		if row.workload != nil {
			return liveOutcome{rolloutOnly: &row}
		}
		return liveOutcome{unchanged: true}
	}
	if capacityKind(row) || storageKind(row) {
		row.capacityPair = &workloadPair{current.Object, after}
	}
	row.WhatChanged = hint(row.Edits)
	return liveOutcome{row: &row}
}

// carryHelmMetadata copies the metadata Helm puts on every object it applies,
// from the live object into the dry-run object. flate's render has none of it,
// since it is not in the release manifest, and with server-side apply
// helm-controller owns it, so a dry run without it would drop it and show a
// false removal on every object.
func carryHelmMetadata(apply, current *unstructured.Unstructured) {
	annotations, labels := apply.GetAnnotations(), apply.GetLabels()
	for _, key := range []string{"meta.helm.sh/release-name", "meta.helm.sh/release-namespace"} {
		if value, ok := current.GetAnnotations()[key]; ok {
			if _, set := annotations[key]; !set {
				if annotations == nil {
					annotations = map[string]string{}
				}
				annotations[key] = value
			}
		}
	}
	if value, ok := current.GetLabels()["app.kubernetes.io/managed-by"]; ok {
		if _, set := labels["app.kubernetes.io/managed-by"]; !set {
			if labels == nil {
				labels = map[string]string{}
			}
			labels["app.kubernetes.io/managed-by"] = value
		}
	}
	if annotations != nil {
		apply.SetAnnotations(annotations)
	}
	if labels != nil {
		apply.SetLabels(labels)
	}
}

// keepOfflineRows drops the offline rows that the live diff replaces. The
// live diff covers every created and changed object in the render, so the
// offline comparison with the base still supplies only the deletions.
//
// An object that left one Kustomization for another is a deletion in the base
// comparison, but kustomize-controller's garbage collection skips an object
// whose owner labels changed, so a deletion of an object that the head still
// renders is dropped.
func keepOfflineRows(r *report, rendered []*unstructured.Unstructured) {
	type identity struct{ group, kind, namespace, name string }
	idOf := func(apiVersion, kind, namespace, name string) identity {
		group, _, _ := strings.Cut(apiVersion, "/")
		if !strings.Contains(apiVersion, "/") {
			group = ""
		}
		return identity{group, kind, namespace, name}
	}
	inHead := make(map[identity]bool, len(rendered))
	for _, obj := range rendered {
		inHead[idOf(obj.GetAPIVersion(), obj.GetKind(), obj.GetNamespace(), obj.GetName())] = true
	}
	r.Changes = slices.DeleteFunc(r.Changes, func(row change) bool {
		return row.Action != deleted || inHead[idOf(row.APIVersion, row.Kind, row.Namespace, row.Name)]
	})
	r.rolloutOnly = nil
}

// applyLiveDiff runs the live diff and merges it into r.
func applyLiveDiff(api liveAPI, binary, path string, restrictEgress bool, env, supply []string, r *report, offlineRows bool) {
	rendered, err := readRenderedObjects(binary, path, restrictEgress, env, supply)
	if err != nil {
		r.LiveDiffWarning = "The live diff could not be computed: " + err.Error() + "."
		if r.Status == "ok" {
			r.Status = "partial"
		}
		return
	}
	ctx, cancel := context.WithTimeout(runContext(), liveDiffTimeout)
	defer cancel()
	var missing map[schema.GroupVersionKind]bool
	if r.Validation != nil && r.Validation.ClusterSchemas != nil {
		missing = r.Validation.ClusterSchemas.missingCRDs
	}
	rows, rolloutOnly, info := liveChanges(ctx, api, rendered, missing)
	if offlineRows {
		keepOfflineRows(r, rendered)
	}
	info.offlineBase = offlineRows
	if fromInventories, fallback := readDeletions(ctx, api, binary, path, restrictEgress, env, supply, rendered, r, &info); fromInventories && offlineRows {
		// The inventories are what Flux prunes by, so the base comparison's
		// deletions are not used, except for an owner that no inventory
		// describes. Only deletions were kept in the base rows.
		r.Changes = slices.DeleteFunc(r.Changes, func(row change) bool {
			return row.Source == sourceBase && !fallback[owner{Kind: row.Owner.Kind, Namespace: row.Owner.Namespace, Name: row.Owner.Name}]
		})
	}
	r.Changes = append(r.Changes, rows...)
	r.rolloutOnly = append(r.rolloutOnly, rolloutOnly...)
	sortChanges(r)
	r.LiveDiff = &info
	r.Live.diffed = true
	if len(info.Failed) > 0 && r.Status == "ok" {
		r.Status = "partial"
	}
}

func (info liveDiffReport) markdown() string {
	var out strings.Builder
	info.deletionsMarkdown(&out)
	out.WriteString(approximateWarning(info.Releases))
	if info.HelmHooks > 0 {
		fmt.Fprintf(&out, "Helm hooks not compared: %d (helm-controller does not apply them, and Helm usually deletes them after they run).\n\n", info.HelmHooks)
	}
	if info.OmittedRBAC > 0 || info.OmittedPolicy > 0 {
		fmt.Fprintf(&out, "RBAC objects omitted: %d (a server-side dry run of those kinds needs escalate and bind). Admission policy objects omitted: %d.\n\n",
			info.OmittedRBAC, info.OmittedPolicy)
	}
	if info.NotApplied > 0 {
		fmt.Fprintf(&out, "Objects that Flux does not apply, so they are not compared: %d (`kustomize.toolkit.fluxcd.io/ssa: Ignore`, `ssa: IfNotPresent` on an object that exists, or `reconcile: disabled`).\n\n", info.NotApplied)
	}
	if n := len(info.Failed); n > 0 {
		noun := "objects"
		if n == 1 {
			noun = "object"
		}
		fmt.Fprintf(&out, "⚠️ %d %s could not be compared live:\n\n", n, noun)
		for i, failure := range info.Failed {
			if i == maxLiveFailures {
				fmt.Fprintf(&out, "- and %d more\n", n-maxLiveFailures)
				break
			}
			fmt.Fprintf(&out, "- %s %s (%s)\n", plain(failure.Kind), inlineCode(resourceName(failure.Namespace, failure.Name)), plain(failure.Reason))
		}
		out.WriteByte('\n')
	}
	return out.String()
}

// fluxMarkers are the per-object markers that tell kustomize-controller to
// leave an object alone. Flux reads them from annotations and from labels.
type fluxMarker struct {
	ssa               string
	reconcileDisabled bool
}

func fluxMarkers(obj *unstructured.Unstructured) fluxMarker {
	value := func(key string) string {
		if v, ok := obj.GetAnnotations()[key]; ok {
			return v
		}
		return obj.GetLabels()[key]
	}
	return fluxMarker{
		ssa:               value("kustomize.toolkit.fluxcd.io/ssa"),
		reconcileDisabled: value("kustomize.toolkit.fluxcd.io/reconcile") == "disabled",
	}
}

const maxApproximateNames = 5

// approximateWarning is one warning for the approximate releases that show
// rows. Listing every release would grow with the cluster.
func approximateWarning(releases []liveRelease) string {
	var shown []liveRelease
	for _, release := range releases {
		if release.Approximate && release.changed > 0 {
			shown = append(shown, release)
		}
	}
	const effect = "so a field that the chart removed can still be live and show as unchanged. Their rows are marked (approximate).\n\n"
	switch len(shown) {
	case 0:
		return ""
	case 1:
		why := "it applies client-side"
		if shown[0].Method == methodUnknown {
			why = "its apply method could not be determined"
		}
		return fmt.Sprintf("⚠️ HelmRelease %s cannot be compared exactly: %s, so a field that the chart removed can still be live and show as unchanged. Its rows are marked (approximate).\n\n",
			inlineCode(resourceName(shown[0].Namespace, shown[0].Name)), why)
	}
	var names []string
	for _, release := range shown[:min(len(shown), maxApproximateNames)] {
		names = append(names, inlineCode(resourceName(release.Namespace, release.Name)))
	}
	list := strings.Join(names, ", ")
	if len(shown) > maxApproximateNames {
		list += fmt.Sprintf(" and %d more", len(shown)-maxApproximateNames)
	} else {
		head, last := strings.Join(names[:len(names)-1], ", "), names[len(names)-1]
		list = head + " and " + last
	}
	return fmt.Sprintf("⚠️ HelmReleases %s cannot be compared exactly: they apply client-side or their apply method could not be determined, "+effect, list)
}
