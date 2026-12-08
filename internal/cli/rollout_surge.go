package cli

import (
	"fmt"
	"slices"
)

func items(value any) []any {
	list, _ := value.([]any)
	return list
}

func (w rolloutWorkload) reliesOnSurge() bool {
	if w.Strategy != "RollingUpdate" {
		return false
	}
	switch w.Kind {
	case "Deployment":
		if *w.Replicas == 0 {
			return false
		}
		surge, unavailable := w.deploymentLimits()
		return surge > 0 && unavailable < int64(*w.Replicas)
	case "DaemonSet":
		// A positive percentage rounds up to at least one pod for a nonempty
		// DaemonSet, regardless of the number of nodes.
		return resolveLimit(w.MaxSurge, 1, true) > 0
	default:
		// StatefulSets replace pods in place and reuse ordinal claims, including
		// those provisioned from volumeClaimTemplates. They never surge.
		return false
	}
}

func (w *rolloutWorkload) checkSurge(object any, index rolloutIndex) {
	if !w.reliesOnSurge() {
		return
	}
	pod := field(object, "spec", "template", "spec")
	if claim, mode := surgeClaim(pod, w.Namespace, index); mode != "" {
		w.warn("surge-pvc", fmt.Sprintf("A surge pod may not start: it needs the %s volume %s, which the old pod still holds.", mode, inlineCode(claim)))
	}
	if port := surgeHostPort(pod); port != nil {
		w.warn("surge-hostport", fmt.Sprintf("A surge pod may not start: container port %d uses a hostPort.", *port))
	}
	labels, _ := field(object, "spec", "template", "metadata", "labels").(map[string]any)
	for _, term := range items(field(pod, "affinity", "podAntiAffinity", "requiredDuringSchedulingIgnoredDuringExecution")) {
		if matchesPod(field(term, "labelSelector"), labels) {
			w.warn("surge-antiaffinity", "A surge pod may not start: required pod anti-affinity keeps it off the old pod's node, so it needs another eligible node.")
			break
		}
	}
	for _, container := range items(field(pod, "containers")) {
		if field(container, "readinessProbe") == nil {
			name, _ := field(container, "name").(string)
			w.warn("no-readiness", fmt.Sprintf("No readiness probe on container %s: the old pod can stop before the new one serves traffic.", inlineCode(name)))
		}
	}
}

func surgeHostPort(pod any) *int {
	for _, group := range []string{"containers", "initContainers"} {
		for _, container := range items(field(pod, group)) {
			for _, port := range items(field(container, "ports")) {
				if hostPort := integer(field(port, "hostPort")); hostPort != nil && *hostPort > 0 {
					if containerPort := integer(field(port, "containerPort")); containerPort != nil {
						return containerPort
					}
					return hostPort
				}
			}
		}
	}
	return nil
}

func surgeClaim(pod any, namespace string, index rolloutIndex) (string, string) {
	for _, volume := range items(field(pod, "volumes")) {
		claim, _ := field(volume, "persistentVolumeClaim", "claimName").(string)
		if claim == "" {
			continue
		}
		modes := index[rolloutKey{"PersistentVolumeClaim", namespace, claim}].Spec.AccessModes
		for _, mode := range []string{"ReadWriteOncePod", "ReadWriteOnce"} {
			if slices.Contains(modes, mode) {
				return claim, mode
			}
		}
	}
	return "", ""
}

func matchesPod(value any, labels map[string]any) bool {
	selector, ok := value.(map[string]any)
	if !ok {
		return false
	}
	matchLabels, _ := selector["matchLabels"].(map[string]any)
	for key, value := range matchLabels {
		expected, ok := value.(string)
		if actual, present := labels[key].(string); !ok || !present || actual != expected {
			return false
		}
	}
	for _, expr := range items(selector["matchExpressions"]) {
		key, _ := field(expr, "key").(string)
		label, present := labels[key].(string)
		switch field(expr, "operator") {
		case "In":
			if !present || !slices.Contains(items(field(expr, "values")), any(label)) {
				return false
			}
		case "Exists":
			if !present {
				return false
			}
		default:
			return false
		}
	}
	return true
}
