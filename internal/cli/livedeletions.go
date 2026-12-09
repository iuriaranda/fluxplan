package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"

	"github.com/iuriaranda/fluxplan/internal/cluster"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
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
	cmd := flateCommand(binary, env, restrictEgress, supply, "build", "--only-kinds=Secret,CustomResourceDefinition", "-p", path, "-o", "json")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, &liveBuildError{"could not start flate"}
	}
	if err := cmd.Start(); err != nil {
		return nil, &liveBuildError{"could not start flate"}
	}
	input := &io.LimitedReader{R: stdout, N: liveBuildLimit}
	objects, readErr := decodeHeadIdentities(input)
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

// inventoryDeletions is what the Flux inventories say about the head.
type inventoryDeletions struct {
	rows                []change
	rbac, policy        int
	unreadable          int
	inventoriesCompared int
}

// deletionsFromInventories lists the objects that a Flux Kustomization or
// HelmRelease applied and that the head no longer renders. Flux prunes them.
//
// Only the owners that the head renders are compared. An inventory of a
// Kustomization that is not in the render belongs to something this checkout
// does not describe, so its objects are not deletions of this change.
// Inventory entries carry identity and no content, so a deleted row has no
// manifest. A Secret that the head adds and that no inventory lists is a
// created row, by identity too.
func deletionsFromInventories(inventories []cluster.Inventory, rendered []*unstructured.Unstructured, head []headObject) inventoryDeletions {
	inHead, owners := headIndex(rendered, head)

	var result inventoryDeletions
	listed := map[objectKey]bool{}
	for _, inventory := range inventories {
		for _, ref := range inventory.Objects {
			listed[keyOf(ref.Group, ref.Kind, ref.Namespace, ref.Name)] = true
		}
	}
	seen := map[objectKey]bool{}
	for _, inventory := range inventories {
		own := owner{Kind: inventory.Kind, Namespace: inventory.Namespace, Name: inventory.Name}
		if !owners[own] {
			continue
		}
		result.inventoriesCompared++
		result.unreadable += inventory.Unreadable
		for _, ref := range inventory.Objects {
			key := keyOf(ref.Group, ref.Kind, ref.Namespace, ref.Name)
			if inHead[key] || seen[key] {
				continue
			}
			seen[key] = true
			switch omittedKind(ref.Group, ref.Kind) {
			case omitRBAC:
				result.rbac++
				continue
			case omitPolicy:
				result.policy++
				continue
			}
			version := cmp.Or(ref.Version, "v1")
			apiVersion := version
			if ref.Group != "" {
				apiVersion = ref.Group + "/" + version
			}
			row := change{
				Source: sourceLive, Action: deleted, APIVersion: apiVersion, Kind: ref.Kind, Namespace: ref.Namespace, Name: ref.Name,
				Owner: own, WhatChanged: "removed", Edits: []edit{}, identityOnly: true,
			}
			if isWorkload(row) {
				row.workload = &workloadPair{old: map[string]any{}, new: nil}
			}
			result.rows = append(result.rows, row)
		}
	}
	for _, obj := range head {
		if obj.group != "" || obj.kind != "Secret" || listed[keyOf(obj.group, obj.kind, obj.namespace, obj.name)] {
			continue
		}
		own := secretOwner(obj.labels)
		if own.Kind == "" {
			own.Kind = "Kustomization"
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
		if group := groupOf(obj.GetAPIVersion()); group == "kustomize.toolkit.fluxcd.io" && obj.GetKind() == "Kustomization" ||
			group == "helm.toolkit.fluxcd.io" && obj.GetKind() == "HelmRelease" {
			addOwner(owner{Kind: obj.GetKind(), Namespace: obj.GetNamespace(), Name: obj.GetName()})
		}
	}
	for _, obj := range head {
		inHead[keyOf(obj.group, obj.kind, obj.namespace, obj.name)] = true
		addOwner(secretOwner(obj.labels))
	}
	return inHead, owners
}

// readDeletions reads the inventories and the head's Secret and CRD identities
// and merges what they say into r and info. When either cannot be read, the
// deletions stay with the base comparison, if there is one, and info says why.
func readDeletions(ctx context.Context, api liveAPI, binary, path string, restrictEgress bool, env, supply []string, rendered []*unstructured.Unstructured, r *report, info *liveDiffReport) bool {
	unavailable := func(reason string) bool {
		info.DeletionsUnavailable = reason
		if r.Status == "ok" {
			r.Status = "partial"
		}
		return false
	}
	if _, owners := headIndex(rendered, nil); len(owners) == 0 {
		// The head renders no Flux owner, so no inventory is in scope.
		info.DeletionsFromInventories = true
		return true
	}
	inventories, err := api.Inventories(ctx)
	if err != nil {
		return unavailable(cluster.Reason(err))
	}
	head, err := listHeadIdentities(binary, path, restrictEgress, env, supply)
	if err != nil {
		return unavailable("the head's Secrets and CRDs could not be listed: " + err.Error())
	}
	found := deletionsFromInventories(inventories, rendered, head)
	r.Changes = append(r.Changes, found.rows...)
	info.DeletionsFromInventories = true
	info.DeletedRBAC, info.DeletedPolicy, info.Unreadable = found.rbac, found.policy, found.unreadable
	if found.unreadable > 0 && r.Status == "ok" {
		r.Status = "partial"
	}
	return true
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
}
