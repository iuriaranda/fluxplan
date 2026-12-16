package cli

import (
	"fmt"
	"slices"
	"strings"
)

// drainWorkload is an HA workload that no PodDisruptionBudget covers.
type drainWorkload struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Replicas  int    `json:"replicas"`
}

type drainReport struct {
	// Unavailable is set when the lookup that lists PodDisruptionBudgets failed.
	Unavailable bool            `json:"unavailable,omitempty"`
	MissingPDB  []drainWorkload `json:"missingPodDisruptionBudget"`
}

const drainSkippedCheck = "The check for a PodDisruptionBudget that allows no disruptions (disruptionsAllowed: 0) needs live status and is skipped in offline mode."

// labelSelector is the part of a PodDisruptionBudget selector that fluxplan reads.
type labelSelector struct {
	MatchLabels      map[string]string
	MatchExpressions []struct {
		Key, Operator string
		Values        []string
	}
}

// drainCandidates returns the changed or new Deployment and StatefulSet rows
// with more than one replica. A row whose rendered content is unchanged is not
// in r.Changes, so it is not listed. A DaemonSet has no replica count offline.
func drainCandidates(r *report) []change {
	var found []change
	for _, row := range r.Changes {
		if row.workload == nil || row.Action == deleted || (row.Kind != "Deployment" && row.Kind != "StatefulSet") {
			continue
		}
		if replicas := integer(field(row.workload.new, "spec", "replicas")); replicas != nil && *replicas > 1 {
			found = append(found, row)
		}
	}
	return found
}

func podLabels(object any) map[string]string {
	labels, _ := field(object, "spec", "template", "metadata", "labels").(map[string]any)
	result := make(map[string]string, len(labels))
	for key, value := range labels {
		if text, ok := value.(string); ok {
			result[key] = text
		}
	}
	return result
}

// matches reports whether the selector selects a pod with the labels. A nil
// selector selects no pods, and an empty one selects every pod.
func (selector *labelSelector) matches(labels map[string]string) bool {
	if selector == nil {
		return false
	}
	for key, value := range selector.MatchLabels {
		if labels[key] != value {
			return false
		}
	}
	for _, expression := range selector.MatchExpressions {
		value, present := labels[expression.Key]
		switch expression.Operator {
		case "In":
			if !present || !slices.Contains(expression.Values, value) {
				return false
			}
		case "NotIn":
			if present && slices.Contains(expression.Values, value) {
				return false
			}
		case "Exists":
			if !present {
				return false
			}
		case "DoesNotExist":
			if present {
				return false
			}
		}
	}
	return true
}

func (r *report) analyzeDrain(index rolloutIndex, lookupFailed bool) {
	candidates := drainCandidates(r)
	if len(candidates) == 0 {
		return
	}
	if lookupFailed {
		r.Drain = &drainReport{Unavailable: true, MissingPDB: []drainWorkload{}}
		return
	}
	drain := &drainReport{MissingPDB: []drainWorkload{}}
	for _, row := range candidates {
		replicas := integer(field(row.workload.new, "spec", "replicas"))
		labels := podLabels(row.workload.new)
		covered := false
		for key, resource := range index {
			if key.kind == "PodDisruptionBudget" && key.namespace == row.Namespace && resource.Spec.Selector.matches(labels) {
				covered = true
				break
			}
		}
		if !covered {
			drain.MissingPDB = append(drain.MissingPDB, drainWorkload{row.Kind, row.Namespace, row.Name, *replicas})
		}
	}
	slices.SortFunc(drain.MissingPDB, func(a, b drainWorkload) int {
		return strings.Compare(a.Kind+"/"+a.Namespace+"/"+a.Name, b.Kind+"/"+b.Namespace+"/"+b.Name)
	})
	r.Drain = drain
}

func renderDrain(r report) string {
	if r.Drain == nil {
		return ""
	}
	var out strings.Builder
	out.WriteString("\n### Drain safety\n\n")
	if r.Drain.Unavailable {
		out.WriteString("⚠️ PodDisruptionBudgets could not be read, so missing PodDisruptionBudgets are not listed.\n")
		return out.String()
	}
	for _, w := range r.Drain.MissingPDB {
		noun := "replicas"
		if w.Replicas == 1 {
			noun = "replica"
		}
		fmt.Fprintf(&out, "- ⚠️ %s %s has %d %s and no PodDisruptionBudget\n", plain(w.Kind), inlineCode(resourceName(w.Namespace, w.Name)), w.Replicas, noun)
	}
	if len(r.Drain.MissingPDB) == 0 {
		out.WriteString("Every changed or new workload with more than one replica has a PodDisruptionBudget.\n")
	}
	out.WriteString("\n" + drainSkippedCheck + " Drain safety warnings do not fail the run.\n")
	return out.String()
}
