package cli

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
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
		if w.Replicas == nil {
			surge, _ := strconv.Atoi(strings.TrimSuffix(w.MaxSurge, "%"))
			return surge > 0
		}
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
	if claims, mode := w.surgeClaims(pod, index); len(claims) > 0 {
		if len(claims) == 1 {
			w.warn("surge-pvc", fmt.Sprintf("A surge pod may not start: it needs the %s volume %s, which the old pod still holds.", mode, claims[0]))
		} else {
			w.warn("surge-pvc", fmt.Sprintf("A surge pod may not start: it needs the %s volumes %s, which the old pod still holds.", mode, rolloutList(claims, 3)))
		}
	}
	if ports := surgeHostPorts(pod); len(ports) == 1 {
		w.warn("surge-hostport", fmt.Sprintf("A surge pod may not start: container port %s uses a hostPort.", ports[0]))
	} else if len(ports) > 1 {
		w.warn("surge-hostport", fmt.Sprintf("A surge pod may not start: container ports %s use hostPorts.", rolloutList(ports, 5)))
	}
	labels, _ := field(object, "spec", "template", "metadata", "labels").(map[string]any)
	for _, term := range items(field(pod, "affinity", "podAntiAffinity", "requiredDuringSchedulingIgnoredDuringExecution")) {
		if !matchesPodNamespace(term, w.Namespace) || !matchesPod(field(term, "labelSelector"), labels) {
			continue
		}
		key, _ := field(term, "topologyKey").(string)
		if key == "kubernetes.io/hostname" {
			w.warn("surge-antiaffinity", "A surge pod may not start: required pod anti-affinity keeps it off the old pod's node, so it needs another eligible node.")
		} else {
			w.warn("surge-antiaffinity", fmt.Sprintf("A surge pod may not start: required pod anti-affinity with topology key %s keeps it out of the old pod's topology domain, so it needs another eligible domain.", inlineCode(key)))
		}
		break
	}
	var unready []string
	for _, container := range items(field(pod, "containers")) {
		if field(container, "readinessProbe") == nil {
			name, _ := field(container, "name").(string)
			unready = append(unready, inlineCode(name))
		}
	}
	if len(unready) == 1 {
		w.warn("no-readiness", fmt.Sprintf("No readiness probe on container %s: the old pod can stop before the new one serves traffic.", unready[0]))
	} else if len(unready) > 1 {
		w.warn("no-readiness", fmt.Sprintf("No readiness probe on containers %s: the old pod can stop before the new one serves traffic.", rolloutList(unready, 3)))
	}
}

func rolloutList(values []string, limit int) string {
	if len(values) <= limit {
		return strings.Join(values, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(values[:limit], ", "), len(values)-limit)
}

func surgeHostPorts(pod any) []string {
	var ports []string
	for _, group := range []string{"containers", "initContainers"} {
		for _, container := range items(field(pod, group)) {
			for _, port := range items(field(container, "ports")) {
				hostPort := integer(field(port, "hostPort"))
				if hostPort == nil || *hostPort == 0 {
					continue
				}
				containerPort := integer(field(port, "containerPort"))
				if containerPort == nil {
					containerPort = hostPort
				}
				ports = append(ports, strconv.Itoa(*containerPort))
			}
		}
	}
	return ports
}

func (w rolloutWorkload) surgeClaims(pod any, index rolloutIndex) ([]string, string) {
	var claims []string
	var accessMode string
	seen := make(map[string]bool)
	for _, volume := range items(field(pod, "volumes")) {
		claim, _ := field(volume, "persistentVolumeClaim", "claimName").(string)
		if claim == "" || seen[claim] {
			continue
		}
		seen[claim] = true
		modes := index[rolloutKey{"PersistentVolumeClaim", w.Namespace, claim}].Spec.AccessModes
		for _, mode := range []string{"ReadWriteOncePod", "ReadWriteOnce"} {
			// A DaemonSet surges on the same node, where ReadWriteOnce permits both pods.
			if !slices.Contains(modes, mode) || (w.Kind == "DaemonSet" && mode == "ReadWriteOnce") {
				continue
			}
			claims = append(claims, inlineCode(claim))
			if accessMode == "" {
				accessMode = mode
			} else if accessMode != mode {
				accessMode = "exclusive"
			}
			break
		}
	}
	return claims, accessMode
}

// matchesPodNamespace follows the Kubernetes rule that a term applies to the
// union of the listed namespaces and the namespaces its selector picks. An
// empty selector picks every namespace, so it matches whatever the list says.
// A non-empty selector needs live namespace labels, so offline it matches
// nothing.
func matchesPodNamespace(term any, namespace string) bool {
	selector := field(term, "namespaceSelector")
	if match, ok := selector.(map[string]any); ok && len(match) == 0 {
		return true
	}
	namespaces := items(field(term, "namespaces"))
	if len(namespaces) > 0 && !slices.Contains(namespaces, any(namespace)) {
		return false
	}
	return selector == nil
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
