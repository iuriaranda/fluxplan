package cli

import (
	"fmt"
	"slices"
)

// checkHeldBack warns when Flux will not act on the workload. A suspended owner
// or a disabled reconcile stops pruning as well as applying, so a deleted
// workload can stay running.
func (w *rolloutWorkload) checkHeldBack(o owner, object any, index rolloutIndex) {
	blocked, blockedByOwner := "apply this change", "apply this change"
	if w.Action == string(deleted) {
		blocked, blockedByOwner = "delete it", "delete this workload"
	}
	labels, _ := field(object, "metadata", "labels").(map[string]any)
	const reconcile = "kustomize.toolkit.fluxcd.io/reconcile"
	if labels[reconcile] == "disabled" || field(object, "metadata", "annotations", reconcile) == "disabled" {
		w.warn("held-back-disabled", fmt.Sprintf("Held back: reconcile is disabled on this workload, so Flux will not %s.", blocked))
	}
	if suspended, ok := index.suspendedOwner(o, w.Namespace, labels); ok {
		w.warn("held-back-suspended", fmt.Sprintf("Held back: %s %s is suspended, so Flux will not %s.", plain(suspended.kind), inlineCode(resourceName(suspended.namespace, suspended.name)), blockedByOwner))
	}
	if w.Action == string(deleted) {
		w.checkPruned(o, object, labels, index)
	}
}

// checkPruned warns when Flux skips the prune for a deleted workload. The
// annotation or label prune: disabled on the object, or spec.prune: false on
// the Kustomization that applies it, leaves the workload running after the
// change merges. A suspended owner is also reported, as held back, so a
// suspended Kustomization with prune: false gets both warnings.
func (w *rolloutWorkload) checkPruned(o owner, object any, labels map[string]any, index rolloutIndex) {
	const prune = "kustomize.toolkit.fluxcd.io/prune"
	const keepsRunning = "so this workload will keep running after the change merges."
	if labels[prune] == "disabled" || field(object, "metadata", "annotations", prune) == "disabled" {
		w.warn("prune-disabled", "Not pruned: prune is disabled on this workload, "+keepsRunning)
	}
	// Only the Kustomization that applies the workload prunes it. A HelmRelease
	// removes its own objects.
	var applying []rolloutKey
	if o.Kind == "Kustomization" {
		applying = append(applying, rolloutKey{o.Kind, o.Namespace, o.Name})
	}
	for _, key := range appendFluxOwners(nil, w.Namespace, labels) {
		if key.kind == "Kustomization" && !slices.Contains(applying, key) {
			applying = append(applying, key)
		}
	}
	for _, key := range applying {
		if resource, ok := index[key]; ok && resource.Spec.Prune != nil && !*resource.Spec.Prune {
			w.warn("prune-disabled-owner", fmt.Sprintf("Not pruned: %s %s sets prune: false, %s", plain(key.kind), inlineCode(resourceName(key.namespace, key.name)), keepsRunning))
			return
		}
	}
}

func (index rolloutIndex) suspendedOwner(o owner, namespace string, labels map[string]any) (rolloutKey, bool) {
	queue := []rolloutKey{{o.Kind, o.Namespace, o.Name}}
	queue = appendFluxOwners(queue, namespace, labels)
	seen := make(map[rolloutKey]bool)
	for len(queue) > 0 {
		key := queue[0]
		queue = queue[1:]
		if seen[key] {
			continue
		}
		seen[key] = true
		resource, ok := index[key]
		if !ok || (key.kind != "Kustomization" && key.kind != "HelmRelease") {
			continue
		}
		if resource.Spec.Suspend {
			return key, true
		}
		queue = appendFluxOwners(queue, key.namespace, resource.Metadata.Labels)
	}
	return rolloutKey{}, false
}

func appendFluxOwners[V any](queue []rolloutKey, namespace string, labels map[string]V) []rolloutKey {
	for _, source := range []struct{ prefix, kind string }{
		{"kustomize.toolkit.fluxcd.io/", "Kustomization"},
		{"helm.toolkit.fluxcd.io/", "HelmRelease"},
	} {
		name, _ := any(labels[source.prefix+"name"]).(string)
		if name == "" {
			continue
		}
		ns, _ := any(labels[source.prefix+"namespace"]).(string)
		if ns == "" {
			ns = namespace
		}
		queue = append(queue, rolloutKey{source.kind, ns, name})
	}
	return queue
}
