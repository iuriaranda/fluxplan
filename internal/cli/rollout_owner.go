package cli

import "fmt"

func (w *rolloutWorkload) checkHeldBack(o owner, object any, index rolloutIndex) {
	labels, _ := field(object, "metadata", "labels").(map[string]any)
	const reconcile = "kustomize.toolkit.fluxcd.io/reconcile"
	if labels[reconcile] == "disabled" || field(object, "metadata", "annotations", reconcile) == "disabled" {
		w.warn("held-back-disabled", "Held back: reconcile is disabled on this workload, so Flux will not apply this change.")
	}
	if suspended, ok := index.suspendedOwner(o, w.Namespace, labels); ok {
		w.warn("held-back-suspended", fmt.Sprintf("Held back: %s %s is suspended, so Flux will not apply this change.", plain(suspended.kind), inlineCode(resourceName(suspended.namespace, suspended.name))))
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
