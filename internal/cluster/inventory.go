package cluster

import (
	"context"
	"errors"
	"fmt"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// ObjectRef names an object by identity. Flux inventories carry nothing else,
// so no object content is ever read through them.
type ObjectRef struct {
	Group, Kind, Namespace, Name string
	// Version is the API version of the kind, as the entry's v field names it.
	Version string
}

// Inventory is the list of objects that one Flux Kustomization or HelmRelease
// applied. Unreadable counts entries whose id could not be parsed.
//
// Recorded is false when the object has no status.inventory: a Kustomization
// that has not reconciled, or a HelmRelease that has not installed, upgraded or
// rolled back under Flux 2.8 or later. Its Objects are then empty because
// nothing is known, not because nothing was applied. Prune is the spec.prune
// of a Kustomization, nil when the spec does not say, and Suspend is spec.suspend.
type Inventory struct {
	Kind, Namespace, Name string
	Objects               []ObjectRef
	Unreadable            int
	Recorded              bool
	Prune                 *bool
	Suspend               bool
	DeletionPolicy        string // Empty means MirrorPrune for a removed Kustomization.
}

const inventoryPageSize = 500

var (
	kustomizationKind = schema.GroupVersionKind{Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Kind: "Kustomization"}
	helmReleaseKind   = schema.GroupVersionKind{Group: "helm.toolkit.fluxcd.io", Version: "v2", Kind: "HelmRelease"}
)

// ParseInventoryID reads an inventory entry id, which Flux writes as
// namespace_name_group_kind. The namespace and the group are empty for a
// cluster-scoped and a core object, and a colon in the name is written as a
// double underscore.
func ParseInventoryID(id string) (ObjectRef, error) {
	bad := fmt.Errorf("inventory id is not namespace_name_group_kind")
	namespace, rest, ok := strings.Cut(id, "_")
	if !ok {
		return ObjectRef{}, bad
	}
	last := strings.LastIndex(rest, "_")
	if last < 0 {
		return ObjectRef{}, bad
	}
	kind := rest[last+1:]
	rest = rest[:last]
	split := strings.LastIndex(rest, "_")
	if split < 0 {
		return ObjectRef{}, bad
	}
	group, name := rest[split+1:], strings.ReplaceAll(rest[:split], "__", ":")
	if kind == "" || name == "" {
		return ObjectRef{}, bad
	}
	return ObjectRef{Group: group, Kind: kind, Namespace: namespace, Name: name}, nil
}

// Inventories reads the inventories of every Flux Kustomization and
// HelmRelease in the cluster. Only status.inventory is kept. A cluster without
// HelmReleases still answers, but one that serves no Kustomizations fails with
// ErrNoSuchKind.
func (c *Client) Inventories(ctx context.Context) ([]Inventory, error) {
	var all []Inventory
	for _, gvk := range []schema.GroupVersionKind{kustomizationKind, helmReleaseKind} {
		found, err := c.inventoriesOf(ctx, gvk)
		if errors.Is(err, ErrNoSuchKind) && gvk == helmReleaseKind {
			continue
		}
		if err != nil {
			return nil, err
		}
		all = append(all, found...)
	}
	return all, nil
}

func (c *Client) inventoriesOf(ctx context.Context, gvk schema.GroupVersionKind) ([]Inventory, error) {
	found, err := c.lookup(gvk)
	if err != nil {
		return nil, err
	}
	dyn, err := c.dynamicClient()
	if err != nil {
		return nil, err
	}
	resource := dyn.Resource(schema.GroupVersionResource{Group: gvk.Group, Version: gvk.Version, Resource: found.Name})
	var result []Inventory
	options := metav1.ListOptions{Limit: inventoryPageSize}
	for {
		page, err := resource.List(ctx, options)
		if err != nil {
			return nil, err
		}
		for i := range page.Items {
			item := &page.Items[i]
			inventory := Inventory{Kind: gvk.Kind, Namespace: item.GetNamespace(), Name: item.GetName()}
			_, inventory.Recorded, _ = unstructured.NestedFieldNoCopy(item.Object, "status", "inventory")
			if prune, found, err := unstructured.NestedBool(item.Object, "spec", "prune"); found && err == nil {
				inventory.Prune = &prune
			}
			inventory.DeletionPolicy, _, _ = unstructured.NestedString(item.Object, "spec", "deletionPolicy")
			inventory.Suspend, _, _ = unstructured.NestedBool(item.Object, "spec", "suspend")
			entries, _, err := unstructured.NestedSlice(item.Object, "status", "inventory", "entries")
			if err != nil {
				inventory.Unreadable++
			}
			for _, entry := range entries {
				fields, _ := entry.(map[string]any)
				id, _ := fields["id"].(string)
				ref, err := ParseInventoryID(id)
				if err != nil {
					inventory.Unreadable++
					continue
				}
				ref.Version, _ = fields["v"].(string)
				inventory.Objects = append(inventory.Objects, ref)
			}
			result = append(result, inventory)
		}
		if page.GetContinue() == "" {
			return result, nil
		}
		options.Continue = page.GetContinue()
	}
}
