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
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const (
	// liveFieldManager is the field manager kustomize-controller applies as.
	// Applying as the same manager lets the dry run drop fields that the
	// controller applied before and the render no longer has.
	liveFieldManager = "kustomize-controller"
	liveDiffWorkers  = 8
	liveBuildLimit   = 256 << 20
	maxLiveFailures  = 10
)

var liveDiffTimeout = 5 * time.Minute

// liveAPI is the part of the guarded cluster client that the live diff uses.
type liveAPI interface {
	Get(ctx context.Context, obj *unstructured.Unstructured) (*unstructured.Unstructured, error)
	DryRunApply(ctx context.Context, obj *unstructured.Unstructured, manager string) (*unstructured.Unstructured, error)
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
	HelmRelease   int           `json:"helmRelease"`
	Failed        []liveFailure `json:"failed,omitempty"`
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
func omitted(apiVersion, kind string) omission {
	group, _, hasVersion := strings.Cut(apiVersion, "/")
	if !hasVersion {
		group = ""
	}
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
	row         *change
	unchanged   bool
	failure     *liveFailure
	rolloutOnly *change
}

// liveChanges compares the rendered objects with the cluster. It sends each
// Kustomization-owned object to the API server as a forced server-side dry-run
// apply and diffs the object that comes back, which carries the server's
// defaults, against the live object.
func liveChanges(ctx context.Context, api liveAPI, rendered []*unstructured.Unstructured) ([]change, []change, liveDiffReport) {
	var info liveDiffReport
	type job struct {
		obj   *unstructured.Unstructured
		owner owner
	}
	var jobs []job
	for _, obj := range rendered {
		switch omitted(obj.GetAPIVersion(), obj.GetKind()) {
		case omitSecret:
			continue
		case omitRBAC:
			info.OmittedRBAC++
			continue
		case omitPolicy:
			info.OmittedPolicy++
			continue
		}
		own := secretOwner(obj.GetLabels())
		if own.Kind == "HelmRelease" {
			info.HelmRelease++
			continue
		}
		if own.Kind == "" {
			own.Kind = "Kustomization"
		}
		jobs = append(jobs, job{obj, own})
	}
	info.Compared = len(jobs)

	outcomes := make([]liveOutcome, len(jobs))
	var wg sync.WaitGroup
	slots := make(chan struct{}, liveDiffWorkers)
	for i, j := range jobs {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			outcomes[i] = compareLive(ctx, api, j.obj, j.owner)
		}()
	}
	wg.Wait()

	var rows, rolloutOnly []change
	for _, outcome := range outcomes {
		switch {
		case outcome.failure != nil:
			info.Failed = append(info.Failed, *outcome.failure)
		case outcome.row != nil:
			rows = append(rows, *outcome.row)
		case outcome.rolloutOnly != nil:
			info.Unchanged++
			rolloutOnly = append(rolloutOnly, *outcome.rolloutOnly)
		default:
			info.Unchanged++
		}
	}
	slices.SortFunc(info.Failed, func(a, b liveFailure) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Name, b.Name))
	})
	return rows, rolloutOnly, info
}

func compareLive(ctx context.Context, api liveAPI, desired *unstructured.Unstructured, own owner) liveOutcome {
	apply := desired.DeepCopy()
	unstructured.RemoveNestedField(apply.Object, "status")
	fail := func(err error) liveOutcome {
		return liveOutcome{failure: &liveFailure{Kind: apply.GetKind(), Namespace: apply.GetNamespace(), Name: apply.GetName(), Reason: cluster.Reason(err)}}
	}
	row := change{
		APIVersion: apply.GetAPIVersion(), Kind: apply.GetKind(), Namespace: apply.GetNamespace(), Name: apply.GetName(),
		Owner: own, Edits: []edit{},
	}

	current, err := api.Get(ctx, apply)
	if err != nil && !cluster.IsNotFound(err) {
		return fail(err)
	}
	result, applyErr := api.DryRunApply(ctx, apply, liveFieldManager)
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
		manifest := stored.DeepCopy().Object
		unstructured.RemoveNestedField(manifest, "status")
		row.Action, row.WhatChanged, row.manifest = created, "added", strip(manifest)
		if isWorkload(row) {
			row.workload = &workloadPair{nil, cloneObject(manifest)}
		}
		return liveOutcome{row: &row}
	}
	if applyErr != nil {
		return fail(applyErr)
	}

	before, after := current.DeepCopy().Object, result.DeepCopy().Object
	unstructured.RemoveNestedField(before, "status")
	unstructured.RemoveNestedField(after, "status")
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
	row.WhatChanged = hint(row.Edits)
	return liveOutcome{row: &row}
}

// keepOfflineRows drops the offline rows that the live diff replaces. The
// live diff covers Kustomization-owned objects that exist in the render, so
// the offline comparison with the base still supplies deletions and
// HelmRelease-owned objects.
func keepOfflineRows(r *report) {
	keep := func(row change) bool { return row.Action == deleted || row.Owner.Kind == "HelmRelease" }
	r.Changes = slices.DeleteFunc(r.Changes, func(row change) bool { return !keep(row) })
	r.rolloutOnly = slices.DeleteFunc(r.rolloutOnly, func(row change) bool { return row.Owner.Kind != "HelmRelease" })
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
	rows, rolloutOnly, info := liveChanges(ctx, api, rendered)
	if offlineRows {
		keepOfflineRows(r)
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
	if info.OmittedRBAC > 0 || info.OmittedPolicy > 0 {
		fmt.Fprintf(&out, "RBAC objects omitted: %d (a server-side dry run of those kinds needs escalate and bind). Admission policy objects omitted: %d.\n\n",
			info.OmittedRBAC, info.OmittedPolicy)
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
