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
	for _, count := range []struct {
		n     int
		label string
	}{
		{summary.Rolls, "will roll"},
		{summary.New, "new"},
		{summary.Deleted, "deleted"},
		{summary.Warnings, "warnings"},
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
	if remaining := len(rollout.Workloads) - len(workloads); remaining > 0 {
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
	return strings.Join(details, ", ")
}
