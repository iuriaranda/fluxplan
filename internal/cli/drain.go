package cli

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// drainWorkload is an HA workload that no PodDisruptionBudget covers.
type drainWorkload struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Replicas  int    `json:"replicas"`
	Reason    string `json:"reason,omitempty"`
}

type pdbLoss struct {
	namespace string
	selector  labelSelector
	removed   bool
}

type drainReport struct {
	// Unavailable is set when the lookup that lists PodDisruptionBudgets failed.
	Unavailable bool            `json:"unavailable,omitempty"`
	MissingPDB  []drainWorkload `json:"missingPodDisruptionBudget"`
	// Omitted counts the entries past the full-report limit.
	Omitted int `json:"omittedMissingPodDisruptionBudget,omitempty"`

	zeroBudgets      []string
	failedNamespaces []string
}

const (
	drainCommentLimit = 20
	drainFullLimit    = 200
)

const drainSkippedOffline = "The check for a PodDisruptionBudget that allows no disruptions (disruptionsAllowed: 0) needs live status and is skipped in offline mode."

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
		if got, present := labels[key]; !present || got != value {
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
			// As in Kubernetes, NotIn also matches a pod that has no such label.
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
	if len(candidates) == 0 && len(r.pdbLosses) == 0 {
		return
	}
	drain := &drainReport{Unavailable: lookupFailed, MissingPDB: []drainWorkload{}}
	selectors := make(map[string][]*labelSelector)
	for key, resource := range index {
		if key.kind == "PodDisruptionBudget" {
			selectors[key.namespace] = append(selectors[key.namespace], resource.Spec.Selector)
		}
	}
	if !lookupFailed && len(r.pdbLosses) > 0 {
		drain.MissingPDB = r.uncoveredAfterPDBChange(index, selectors)
		if len(candidates) == 0 && len(drain.MissingPDB) == 0 {
			return
		}
	}
	r.Drain = drain
	if r.Live.Status == liveOK {
		drain.checkLive(r.Live, candidates)
	}
	if lookupFailed {
		return
	}
	for _, row := range candidates {
		replicas := integer(field(row.workload.new, "spec", "replicas"))
		labels := podLabels(row.workload.new)
		if !coveredByPDB(selectors[row.Namespace], labels) {
			drain.MissingPDB = append(drain.MissingPDB, drainWorkload{row.Kind, row.Namespace, row.Name, *replicas, ""})
		}
	}
	slices.SortFunc(drain.MissingPDB, func(a, b drainWorkload) int {
		return strings.Compare(a.Kind+"/"+a.Namespace+"/"+a.Name, b.Kind+"/"+b.Namespace+"/"+b.Name)
	})
	if extra := len(drain.MissingPDB) - drainFullLimit; extra > 0 {
		drain.Omitted = extra
		drain.MissingPDB = drain.MissingPDB[:drainFullLimit]
	}
}

func (r *report) uncoveredAfterPDBChange(index rolloutIndex, selectors map[string][]*labelSelector) []drainWorkload {
	changedWorkloads := map[rolloutKey]bool{}
	for _, row := range r.Changes {
		if row.workload != nil {
			changedWorkloads[rolloutKey{row.Kind, row.Namespace, row.Name}] = true
		}
	}
	missing := []drainWorkload{}
	for key, workload := range index {
		if (key.kind != "Deployment" && key.kind != "StatefulSet") || workload.Spec.Replicas <= 1 || changedWorkloads[key] {
			continue
		}
		labels := workload.Spec.Template.Metadata.Labels
		for _, pdb := range r.pdbLosses {
			if pdb.namespace != key.namespace || !pdb.selector.matches(labels) {
				continue
			}
			if !coveredByPDB(selectors[key.namespace], labels) {
				reason := "PDB selector changed"
				if pdb.removed {
					reason = "PDB removed"
				}
				missing = append(missing, drainWorkload{key.kind, key.namespace, key.name, workload.Spec.Replicas, reason})
			}
			break
		}
	}
	return missing
}

func coveredByPDB(selectors []*labelSelector, labels map[string]string) bool {
	return slices.ContainsFunc(selectors, func(selector *labelSelector) bool {
		return selector.matches(labels)
	})
}

func (d *drainReport) checkLive(live liveCheck, candidates []change) {
	namespaces := make(map[string]bool)
	for _, row := range candidates {
		namespaces[row.Namespace] = true
	}
	for _, w := range d.MissingPDB {
		namespaces[w.Namespace] = true
	}
	if namespaces[""] {
		delete(namespaces, "")
		namespaces["default"] = true
	}

	ctx, cancel := context.WithTimeout(runContext(), liveProbeTimeout)
	defer cancel()
	for _, ns := range slices.Sorted(maps.Keys(namespaces)) {
		names, err := live.client.ZeroDisruptionBudgets(ctx, ns)
		if err != nil {
			d.failedNamespaces = append(d.failedNamespaces, ns)
			continue
		}
		slices.Sort(names)
		for _, name := range names {
			d.zeroBudgets = append(d.zeroBudgets, resourceName(ns, name))
		}
	}
}

func renderDrain(r report, limit int) string {
	if r.Drain == nil {
		return ""
	}
	var out strings.Builder
	out.WriteString("\n### Drain safety\n\n")
	drain := r.Drain
	if drain.Unavailable {
		out.WriteString("⚠️ PodDisruptionBudgets could not be read, so missing PodDisruptionBudgets are not listed.\n\n")
	} else {
		shown := drain.MissingPDB[:min(limit, len(drain.MissingPDB))]
		for _, w := range shown {
			fmt.Fprintf(&out, "- ⚠️ %s %s has %d replicas and no PodDisruptionBudget", plain(w.Kind), inlineCode(resourceName(w.Namespace, w.Name)), w.Replicas)
			if w.Reason != "" {
				fmt.Fprintf(&out, " (%s)", w.Reason)
			}
			out.WriteByte('\n')
		}
		if len(drain.MissingPDB) == 0 {
			out.WriteString("Every changed or new workload with more than one replica has a PodDisruptionBudget.\n")
		}
		total := len(drain.MissingPDB) + drain.Omitted
		switch remaining := total - len(shown); {
		case remaining == 0:
		case len(shown) == 0:
			// No entry fits. Say how many workloads are missing a
			// PodDisruptionBudget and how many the full report lists.
			noun, verb := "workloads", "have"
			if total == 1 {
				noun, verb = "workload", "has"
			}
			fmt.Fprintf(&out, "%d %s %s no PodDisruptionBudget.", total, noun, verb)
			if len(drain.MissingPDB) < total {
				fmt.Fprintf(&out, " The full report lists %d.", len(drain.MissingPDB))
			}
			out.WriteByte('\n')
		case len(shown) < len(drain.MissingPDB):
			fmt.Fprintf(&out, "\nand %d more in the full report\n", remaining)
		default:
			fmt.Fprintf(&out, "\nand %d more\n", remaining)
		}
		out.WriteByte('\n')
	}
	switch r.Live.Status {
	case liveOK:
		if limit == drainFullLimit {
			// The full report includes every live result.
			limit = max(len(drain.zeroBudgets), len(drain.failedNamespaces))
		}
		for _, name := range drain.zeroBudgets[:min(limit, len(drain.zeroBudgets))] {
			fmt.Fprintf(&out, "- ⚠️ PodDisruptionBudget %s allows no disruptions (disruptionsAllowed: 0)\n", inlineCode(name))
		}
		if extra := len(drain.zeroBudgets) - limit; extra > 0 {
			fmt.Fprintf(&out, "%d more PodDisruptionBudgets allow no disruptions.\n", extra)
		}
		for _, ns := range drain.failedNamespaces[:min(limit, len(drain.failedNamespaces))] {
			fmt.Fprintf(&out, "⚠️ Could not read live PodDisruptionBudgets in %s.\n", inlineCode(ns))
		}
		if extra := len(drain.failedNamespaces) - limit; extra > 0 {
			fmt.Fprintf(&out, "⚠️ Could not read live PodDisruptionBudgets in %d more namespaces.\n", extra)
		}
		if len(drain.zeroBudgets) == 0 && len(drain.failedNamespaces) == 0 {
			out.WriteString("No live PodDisruptionBudget reported zero allowed disruptions. ")
		}
	case liveFallback:
		out.WriteString("The live check fell back to offline mode. " + drainSkippedOffline + " ")
	case liveFailed:
		out.WriteString("The live check failed, so the zero-disruption check was skipped. ")
	default:
		out.WriteString(drainSkippedOffline + " ")
	}
	out.WriteString("Drain safety warnings do not fail the run.\n")
	return out.String()
}

// fitDrain shrinks the comment's drain list until the section fits in room.
func fitDrain(r report, room int) string {
	section := renderDrain(r, drainCommentLimit)
	if len(section) <= room || r.Drain == nil {
		return section
	}
	for limit := drainCommentLimit - 1; limit >= 0; limit-- {
		if candidate := renderDrain(r, limit); len(candidate) <= room {
			return candidate
		}
	}
	return renderDrain(r, 0)
}
