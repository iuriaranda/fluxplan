package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/iuriaranda/fluxplan/internal/cluster"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// headObject is the identity of a head object that the live render leaves out:
// a Secret, whose value must not be read, or a CustomResourceDefinition.
type headObject struct {
	group, kind, namespace, name string
	labels                       map[string]string
}

type objectKey struct{ group, kind, namespace, name string }

func keyOf(group, kind, namespace, name string) objectKey {
	return objectKey{group, kind, namespace, name}
}

func groupOf(apiVersion string) string {
	group, _, hasVersion := strings.Cut(apiVersion, "/")
	if !hasVersion {
		return ""
	}
	return group
}

// listHeadIdentities lists the Secrets and CRDs in the head render by identity.
// Only names and labels are decoded. A Secret's content is never kept.
func listHeadIdentities(binary, path string, restrictEgress bool, env, supply []string) ([]headObject, error) {
	return listFromFlate(binary, path, "Secret,CustomResourceDefinition", restrictEgress, env, supply, liveBuildLimit,
		func(message string) error { return &liveBuildError{message} },
		func(input io.Reader) ([]headObject, error) {
			objects, err := decodeHeadIdentities(input)
			if err != nil {
				return nil, &liveBuildError{"flate output was not a list of objects"}
			}
			return objects, nil
		})
}

func decodeHeadIdentities(input io.Reader) ([]headObject, error) {
	dec := json.NewDecoder(input)
	token, err := dec.Token()
	if errors.Is(err, io.EOF) {
		return nil, nil
	}
	if err != nil || token != json.Delim('[') {
		return nil, errors.New("not a list")
	}
	var objects []headObject
	for dec.More() {
		var doc struct {
			APIVersion string
			Kind       string
			Metadata   struct {
				Name, Namespace string
				Labels          map[string]string
			}
		}
		if err := dec.Decode(&doc); err != nil {
			return nil, errors.New("not an object")
		}
		if doc.Kind == "" || doc.Metadata.Name == "" {
			return nil, errors.New("not a Kubernetes object")
		}
		objects = append(objects, headObject{groupOf(doc.APIVersion), doc.Kind, doc.Metadata.Namespace, doc.Metadata.Name, doc.Metadata.Labels})
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	return objects, nil
}

// heldBackObject is an object that the head no longer renders and that Flux
// will not prune. Reason says why, in words that name the owner or the marker.
type heldBackObject struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Reason    string `json:"reason"`
}

// ownerRef names a Flux owner in the report.
type ownerRef struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

// inventoryDeletions is what the Flux inventories say about the head.
type inventoryDeletions struct {
	rows                []change
	rbac, policy        int
	unreadable          int
	inventoriesCompared int
	heldBack            []heldBackObject
	// noInventory lists the owners that record no inventory. Nothing is known
	// about what they applied.
	noInventory []owner
	// optOutUnchecked counts the deleted objects whose prune opt-out was not
	// looked up: Secrets, which are never read, and objects the cluster would
	// not return.
	optOutUnchecked int
	// fallback holds the owners whose objects no inventory lists. The base
	// comparison still speaks for them.
	fallback map[owner]bool
}

type lookupResult int

const (
	unchecked lookupResult = iota
	checked
	skipChartCRD
)

// optOutCheck looks at one object in the cluster for a marker that keeps it
// from being pruned. A CRD without Helm ownership is skipped.
type optOutCheck func(ref cluster.ObjectRef, helm bool) (string, lookupResult)

type ownerSpec struct {
	prune   *bool
	suspend bool
}

func isFluxOwner(ref cluster.ObjectRef) bool {
	return ref.Group == "kustomize.toolkit.fluxcd.io" && ref.Kind == "Kustomization" ||
		ref.Group == "helm.toolkit.fluxcd.io" && ref.Kind == "HelmRelease"
}

// headSpecs reads prune and suspend from the Kustomizations and HelmReleases
// that the head renders. After the change merges these are what Flux runs by.
func headSpecs(rendered []*unstructured.Unstructured) map[owner]ownerSpec {
	specs := map[owner]ownerSpec{}
	for _, obj := range rendered {
		ref := cluster.ObjectRef{Group: groupOf(obj.GetAPIVersion()), Kind: obj.GetKind()}
		if !isFluxOwner(ref) {
			continue
		}
		var spec ownerSpec
		if prune, found, err := unstructured.NestedBool(obj.Object, "spec", "prune"); found && err == nil {
			spec.prune = &prune
		}
		spec.suspend, _, _ = unstructured.NestedBool(obj.Object, "spec", "suspend")
		specs[owner{Kind: obj.GetKind(), Namespace: obj.GetNamespace(), Name: obj.GetName()}] = spec
	}
	return specs
}

// Only removed owners run the finalizer. MirrorPrune (the default)
// follows the same prune setting as a regular reconciliation.
func removedKeepReason(own owner, inv cluster.Inventory) string {
	if own.Kind == "Kustomization" && !inv.Suspend {
		switch inv.DeletionPolicy {
		case "Delete", "WaitForTermination":
			return ""
		case "Orphan":
			return own.label() + " sets deletionPolicy: Orphan"
		}
	}
	return keepReason(own, ownerSpec{inv.Prune, inv.Suspend})
}

// keepReason says why an owner leaves its objects alone, or is empty.
func keepReason(own owner, spec ownerSpec) string {
	switch {
	case spec.suspend:
		return own.label() + " is suspended"
	case own.Kind == "Kustomization" && spec.prune != nil && !*spec.prune:
		return own.label() + " sets prune: false"
	}
	return ""
}

func apiVersionOf(ref cluster.ObjectRef) string {
	version := cmp.Or(ref.Version, "v1")
	if ref.Group == "" {
		return version
	}
	return ref.Group + "/" + version
}

// deletionsFromInventories lists the objects that a Flux Kustomization or
// HelmRelease applied and that the head no longer renders. Flux prunes them.
//
// Only the owners that the head renders are compared. An inventory of a
// Kustomization that is not in the render belongs to something this checkout
// does not describe, so its objects are not deletions of this change. The
// exception is a Kustomization or HelmRelease that a compared inventory lists
// and the head no longer renders: Flux removes it, and what it applied goes
// with it, so its own inventory is read too, down the tree.
//
// Suspension, prune settings, deletion policies and object opt-outs can leave
// objects in place. Those are held back,
// not deleted. An owner with no recorded inventory says nothing, so it is
// listed in noInventory and none of its rows are made up.
//
// Inventory entries carry identity and no content, so a deleted row has no
// manifest. A Secret that the head adds and that no inventory lists is a
// created row, by identity too.
func deletionsFromInventories(inventories []cluster.Inventory, rendered []*unstructured.Unstructured, head []headObject, isClusterScoped func(schema.GroupVersionKind) bool, optOut optOutCheck) inventoryDeletions {
	inHead, owners := headIndex(rendered, head)
	specs := headSpecs(rendered)

	result := inventoryDeletions{fallback: map[owner]bool{}}
	byOwner := map[owner]cluster.Inventory{}
	listed := map[objectKey]bool{}
	for _, inventory := range inventories {
		byOwner[owner{Kind: inventory.Kind, Namespace: inventory.Namespace, Name: inventory.Name}] = inventory
		for _, ref := range inventory.Objects {
			listed[keyOf(ref.Group, ref.Kind, ref.Namespace, ref.Name)] = true
		}
	}
	// Flux omits the namespace for cluster-scoped resources even when the
	// manifest supplies one. Only consult discovery for candidate matches.
	for _, obj := range rendered {
		if obj.GetNamespace() == "" {
			continue
		}
		gvk := obj.GroupVersionKind()
		key := keyOf(gvk.Group, gvk.Kind, "", obj.GetName())
		if listed[key] && isClusterScoped(gvk) {
			inHead[key] = true
		}
	}
	seen := map[objectKey]bool{}
	visited := map[owner]bool{}
	silent := map[owner]bool{}
	missing := func(own owner) {
		silent[own] = true
		result.fallback[own] = true
		result.noInventory = append(result.noInventory, own)
	}

	var emit func(inventory cluster.Inventory, own owner, hold string)
	emit = func(inventory cluster.Inventory, own owner, hold string) {
		helm := own.Kind == "HelmRelease"
		for _, ref := range inventory.Objects {
			key := keyOf(ref.Group, ref.Kind, ref.Namespace, ref.Name)
			if inHead[key] || seen[key] {
				continue
			}
			seen[key] = true
			reason := hold
			if reason == "" {
				switch omittedKind(ref.Group, ref.Kind) {
				case omitRBAC:
					result.rbac++
					continue
				case omitPolicy:
					result.policy++
					continue
				}
				if ref.Group == "" && ref.Kind == "Secret" {
					result.optOutUnchecked++
				} else if optOut != nil {
					var outcome lookupResult
					reason, outcome = optOut(ref, helm)
					if outcome == skipChartCRD {
						continue
					}
					if outcome == unchecked {
						result.optOutUnchecked++
					}
				}
			}
			if reason != "" {
				result.heldBack = append(result.heldBack, heldBackObject{ref.Kind, ref.Namespace, ref.Name, reason})
				continue
			}
			row := change{
				Source: sourceLive, Action: deleted, APIVersion: apiVersionOf(ref), Kind: ref.Kind, Namespace: ref.Namespace, Name: ref.Name,
				Owner: own, WhatChanged: "removed", Edits: []edit{}, identityOnly: true,
			}
			if isWorkload(row) {
				row.workload = &workloadPair{old: map[string]any{}, new: nil}
			}
			result.rows = append(result.rows, row)
			if !isFluxOwner(ref) {
				continue
			}
			child := owner{Kind: ref.Kind, Namespace: ref.Namespace, Name: ref.Name}
			if visited[child] {
				continue
			}
			visited[child] = true
			childInventory, found := byOwner[child]
			switch {
			case !found:
				result.fallback[child] = true
			case !childInventory.Recorded:
				missing(child)
			default:
				result.unreadable += childInventory.Unreadable
				emit(childInventory, child, removedKeepReason(child, childInventory))
			}
		}
	}

	for _, inventory := range inventories {
		own := owner{Kind: inventory.Kind, Namespace: inventory.Namespace, Name: inventory.Name}
		if !owners[own] || visited[own] {
			continue
		}
		visited[own] = true
		if !inventory.Recorded {
			missing(own)
			continue
		}
		result.inventoriesCompared++
		result.unreadable += inventory.Unreadable
		spec, ok := specs[own]
		if !ok {
			spec = ownerSpec{inventory.Prune, inventory.Suspend}
		}
		emit(inventory, own, keepReason(own, spec))
	}
	for _, obj := range head {
		if obj.group != "" || obj.kind != "Secret" || listed[keyOf(obj.group, obj.kind, obj.namespace, obj.name)] {
			continue
		}
		own := secretOwner(obj.labels)
		if silent[own] {
			continue
		}
		result.rows = append(result.rows, change{
			Source: sourceLive, Action: created, APIVersion: "v1", Kind: "Secret", Namespace: obj.namespace, Name: obj.name,
			Owner: own, WhatChanged: "added", Edits: []edit{}, identityOnly: true,
		})
	}
	return result
}

// headIndex lists the identities in the head and the Flux owners it renders.
func headIndex(rendered []*unstructured.Unstructured, head []headObject) (map[objectKey]bool, map[owner]bool) {
	inHead := map[objectKey]bool{}
	owners := map[owner]bool{}
	addOwner := func(o owner) {
		if o.Kind != "" {
			owners[owner{Kind: o.Kind, Namespace: o.Namespace, Name: o.Name}] = true
		}
	}
	for _, obj := range rendered {
		inHead[keyOf(groupOf(obj.GetAPIVersion()), obj.GetKind(), obj.GetNamespace(), obj.GetName())] = true
		addOwner(secretOwner(obj.GetLabels()))
		if isFluxOwner(cluster.ObjectRef{Group: groupOf(obj.GetAPIVersion()), Kind: obj.GetKind()}) {
			addOwner(owner{Kind: obj.GetKind(), Namespace: obj.GetNamespace(), Name: obj.GetName()})
		}
	}
	for _, obj := range head {
		namespace := obj.namespace
		if obj.group == "apiextensions.k8s.io" && obj.kind == "CustomResourceDefinition" {
			namespace = ""
		}
		inHead[keyOf(obj.group, obj.kind, namespace, obj.name)] = true
		addOwner(secretOwner(obj.labels))
	}
	return inHead, owners
}

const (
	// optOutLookupLimit caps the GETs that look for a prune opt-out. A removed
	// owner can list thousands of objects.
	optOutLookupLimit = 200
	// maxListedOwners and maxHeldBack cap the lists in changes.json.
	maxListedOwners = 100
	maxHeldBack     = 100
)

const (
	pruneMarker  = "kustomize.toolkit.fluxcd.io/prune"
	policyMarker = "helm.sh/resource-policy"
)

// optOutLookup reads each deleted object once, as the cluster stores it, and
// tells whether Flux would leave it alone: a prune marker for a Kustomization,
// Helm's keep policy for a HelmRelease.
func optOutLookup(ctx context.Context, api liveAPI) optOutCheck {
	lookups := 0
	return func(ref cluster.ObjectRef, helm bool) (string, lookupResult) {
		if lookups >= optOutLookupLimit {
			return "", unchecked
		}
		lookups++
		obj := &unstructured.Unstructured{}
		obj.SetAPIVersion(apiVersionOf(ref))
		obj.SetKind(ref.Kind)
		obj.SetNamespace(ref.Namespace)
		obj.SetName(ref.Name)
		live, err := api.Get(ctx, obj)
		if err != nil || live == nil {
			return "", unchecked
		}
		if helm {
			// Helm never prunes crds/ entries. Templated CRDs have Helm ownership metadata.
			if ref.Group == "apiextensions.k8s.io" && ref.Kind == "CustomResourceDefinition" &&
				live.GetAnnotations()["meta.helm.sh/release-name"] == "" && live.GetLabels()["app.kubernetes.io/managed-by"] != "Helm" {
				return "", skipChartCRD
			}
			if strings.EqualFold(live.GetAnnotations()[policyMarker], "keep") {
				return "the object has " + policyMarker + ": keep", checked
			}
			return "", checked
		}
		if live.GetAnnotations()[pruneMarker] == "disabled" || live.GetLabels()[pruneMarker] == "disabled" {
			return "the object has " + pruneMarker + ": disabled", checked
		}
		return "", checked
	}
}

// readDeletions reads the inventories and the head's Secret and CRD identities
// and merges what they say into r and info. When either cannot be read, the
// deletions stay with the base comparison, if there is one, and info says why.
// It returns whether the inventories speak, and the owners whose base rows
// stay because no inventory lists their objects.
func readDeletions(ctx context.Context, api liveAPI, binary, path string, restrictEgress bool, env, supply []string, rendered []*unstructured.Unstructured, r *report, info *liveDiffReport) (bool, map[owner]bool) {
	unavailable := func(reason string) (bool, map[owner]bool) {
		info.DeletionsUnavailable = reason
		if r.Status == "ok" {
			r.Status = "partial"
		}
		return false, nil
	}
	if _, owners := headIndex(rendered, nil); len(owners) == 0 {
		info.NoFluxOwner = true
		return false, nil
	}
	inventories, err := api.Inventories(ctx)
	if err != nil {
		return unavailable(cluster.Reason(err))
	}
	head, err := listHeadIdentities(binary, path, restrictEgress, env, supply)
	if err != nil {
		return unavailable("the head's Secrets and CRDs could not be listed: " + err.Error())
	}
	found := deletionsFromInventories(inventories, rendered, head, api.IsClusterScoped, optOutLookup(ctx, api))
	r.Changes = append(r.Changes, found.rows...)
	info.DeletionsFromInventories = true
	info.DeletedRBAC, info.DeletedPolicy, info.Unreadable = found.rbac, found.policy, found.unreadable
	info.OptOutUnchecked = found.optOutUnchecked
	info.HeldBackTotal = len(found.heldBack)
	info.HeldBack = found.heldBack[:min(len(found.heldBack), maxHeldBack)]
	info.NoInventoryTotal = len(found.noInventory)
	for _, own := range found.noInventory[:min(len(found.noInventory), maxListedOwners)] {
		info.NoInventory = append(info.NoInventory, ownerRef{own.Kind, own.Namespace, own.Name})
	}
	if (found.unreadable > 0 || len(found.noInventory) > 0) && r.Status == "ok" {
		r.Status = "partial"
	}
	return true, found.fallback
}

func (info liveDiffReport) deletionsMarkdown(out *strings.Builder) {
	if info.DeletedRBAC > 0 || info.DeletedPolicy > 0 {
		fmt.Fprintf(out, "RBAC objects deleted but not listed: %d. Admission policy objects deleted but not listed: %d.\n\n",
			info.DeletedRBAC, info.DeletedPolicy)
	}
	if n := info.Unreadable; n > 0 {
		noun := "entries"
		if n == 1 {
			noun = "entry"
		}
		fmt.Fprintf(out, "⚠️ %d inventory %s could not be read, so a deletion may be missing.\n\n", n, noun)
	}
	if n := info.NoInventoryTotal; n > 0 {
		names := make([]string, 0, len(info.NoInventory))
		for i, own := range info.NoInventory {
			if i == maxListedNoInventory {
				break
			}
			names = append(names, inlineCode(owner{Kind: own.Kind, Namespace: own.Namespace, Name: own.Name}.label()))
		}
		list := strings.Join(names, ", ")
		if n > len(names) {
			list += fmt.Sprintf(" and %d more", n-len(names))
		}
		subject, pronoun, verb := "owner", "Its", "has"
		if n > 1 {
			subject, pronoun, verb = "owners", "Their", "have"
		}
		fmt.Fprintf(out, "⚠️ %d %s %s no inventory: %s. %s deletions ", n, subject, verb, list, pronoun)
		if info.offlineBase {
			out.WriteString("come from the offline comparison with the base.")
		} else {
			out.WriteString("are not shown.")
		}
		out.WriteString(" A HelmRelease records an inventory from Flux 2.8, when it installs, upgrades or rolls back. A Kustomization records one when it reconciles.\n\n")
	}
	if n := info.HeldBackTotal; n > 0 {
		noun := "objects that the head no longer renders stay"
		if n == 1 {
			noun = "object that the head no longer renders stays"
		}
		fmt.Fprintf(out, "⚠️ Not pruned: %d %s in the cluster:\n\n", n, noun)
		shown := min(len(info.HeldBack), maxListedHeld)
		for _, held := range info.HeldBack[:shown] {
			fmt.Fprintf(out, "- %s %s (%s)\n", plain(held.Kind), inlineCode(resourceName(held.Namespace, held.Name)), plain(held.Reason))
		}
		if n > shown {
			fmt.Fprintf(out, "- and %d more\n", n-shown)
		}
		out.WriteByte('\n')
	}
	if n := info.OptOutUnchecked; n > 0 {
		noun := "objects"
		if n == 1 {
			noun = "object"
		}
		fmt.Fprintf(out, "Prune opt-outs were not checked on %d deleted %s (a Secret is never read, and the cluster may not return an object), so a deleted object may stay in the cluster.\n\n", n, noun)
	}
}

const (
	maxListedNoInventory = 5
	maxListedHeld        = 10
)
