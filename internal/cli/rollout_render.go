package cli

import (
	"fmt"
	"strings"
)

func renderRollout(r report, limit int) string {
	if r.Rollout == nil {
		return ""
	}
	rollout := r.Rollout
	var out strings.Builder
	out.WriteString("\n### Rollout impact\n\n")
	summary := rollout.Summary
	var counts []string
	templateLabel := "template changes"
	if summary.TemplateChanged == 1 {
		templateLabel = "template change"
	}
	warningLabel := "warnings"
	if summary.Warnings == 1 {
		warningLabel = "warning"
	}
	for _, count := range []struct {
		n     int
		label string
	}{
		{summary.Rolls, "will roll"},
		{summary.New, "new"},
		{summary.Deleted, "deleted"},
		{summary.TemplateChanged, templateLabel},
		{summary.Warnings, warningLabel},
	} {
		if count.n > 0 {
			counts = append(counts, fmt.Sprintf("%d %s", count.n, count.label))
		}
	}
	if len(counts) > 0 {
		out.WriteString(strings.Join(counts, " · ") + "\n\n")
	}
	workloads := rollout.Workloads[:min(limit, len(rollout.Workloads))]
	for _, w := range workloads {
		emoji, action := "🔄", w.Action
		switch w.Action {
		case "new":
			emoji = "🆕"
		case "deleted":
			emoji = "🗑️"
		case "template-changed":
			action = "template changed, OnDelete (pods update only when deleted)"
			if w.Kind == "StatefulSet" && w.Replicas == nil {
				action += ", replicas unknown offline"
			}
			if w.partitionHoldsAllPods() {
				unit := "pods"
				if *w.Replicas == 1 {
					unit = "pod"
				}
				action = fmt.Sprintf("template changed, partition %d keeps all %d %s on the old template", *w.Partition, *w.Replicas, unit)
			}
		}
		fmt.Fprintf(&out, "- %s %s %s %s", emoji, plain(w.Kind), inlineCode(resourceName(w.Namespace, w.Name)), action)
		if w.Strategy != "" && w.Action != "template-changed" {
			fmt.Fprintf(&out, " (%s)", w.strategyDescription())
		}
		out.WriteByte('\n')
		for _, warning := range w.Warnings {
			fmt.Fprintf(&out, "  - ⚠️ %s\n", warning.Message)
		}
	}
	if remaining := len(rollout.Workloads) - len(workloads); remaining > 0 && len(workloads) == 0 {
		fmt.Fprintf(&out, "\nAll %d workloads are in the full report.\n", remaining)
	} else if remaining > 0 {
		fmt.Fprintf(&out, "\nand %d more in the full report\n", remaining)
	}
	total := summary.Rolls + summary.New + summary.Deleted + summary.TemplateChanged
	if total > len(rollout.Workloads) {
		fmt.Fprintf(&out, "\n%d workloads omitted by the %d-workload report limit.\n", total-len(rollout.Workloads), rolloutFullLimit)
	}
	if r.RolloutWarning != "" {
		fmt.Fprintf(&out, "\n⚠️ %s\n", r.RolloutWarning)
	}
	if summary.Warnings > 0 || r.RolloutWarning != "" {
		out.WriteString("\nRollout warnings do not fail the run.\n")
	}
	return out.String()
}

func (w rolloutWorkload) strategyDescription() string {
	details := []string{w.Strategy}
	if w.MaxSurge != "" {
		details = append(details, "maxSurge "+w.MaxSurge, "maxUnavailable "+w.MaxUnavailable)
	}
	if w.Partition != nil {
		details = append(details, fmt.Sprintf("partition %d", *w.Partition))
	}
	if w.Kind != "DaemonSet" && w.Replicas == nil {
		details = append(details, "replicas unknown offline")
	}
	return strings.Join(details, ", ")
}

func fitRollout(r report, room int) string {
	section := renderRollout(r, rolloutCommentLimit)
	if len(section) <= room || r.Rollout == nil {
		return section
	}
	// When even the counts do not fit, the table has already used the budget.
	// Show the counts and no entries, so the section adds as little as possible.
	smallest := renderRollout(r, 0)
	if len(smallest) > room {
		return smallest
	}
	for limit := min(rolloutCommentLimit, len(r.Rollout.Workloads)) - 1; limit > 0; limit-- {
		if candidate := renderRollout(r, limit); len(candidate) <= room {
			return candidate
		}
	}
	return smallest
}
