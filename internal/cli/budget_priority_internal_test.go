package cli

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// budgetFixture is the PR's fixture: 60 changed HA Deployments without a
// PodDisruptionBudget and 24 invalid ConfigMaps.
func budgetFixture(drainN int) report {
	d := drainFixtureReport(liveOffline, drainN)
	r := report{Status: "ok", Base: "main", Changes: []change{}, Drain: d.Drain}
	for i := 0; i < 60; i++ {
		r.Changes = append(r.Changes, change{Action: created, APIVersion: "apps/v1", Kind: "Deployment", Namespace: "apps", Name: fmt.Sprintf("app-%02d", i), WhatChanged: "added"})
	}
	v := &validationReport{Checked: 24, Invalid: 24}
	for i := 0; i < 24; i++ {
		v.Errors = append(v.Errors, validationError{Kind: "ConfigMap", Namespace: "apps", Name: fmt.Sprintf("cm-%d", i), Path: "data.x", Message: "invalid type"})
	}
	r.Validation = v
	return r
}

// Validation findings come before table rows. At small budgets the comment
// drops table rows so that findings fit, and it stays within the budget.
func TestSmallBudgetsKeepValidationFindingsWithinTheBudget(t *testing.T) {
	r := budgetFixture(60)
	for _, tc := range []struct {
		budget, findings int
	}{
		{1500, 14},
		{1200, 7},
	} {
		t.Run(fmt.Sprint(tc.budget), func(t *testing.T) {
			posted, _ := renderReport(r, commentLimits{bytes: tc.budget})
			require.LessOrEqual(t, len(posted), tc.budget)
			require.GreaterOrEqual(t, strings.Count(posted, "invalid type"), tc.findings)
			require.Zero(t, strings.Count(posted, "| 🟢 created |"), "table rows give way to findings")
		})
	}
}

func deletedRowsReport(n int) report {
	r := report{Status: "ok", Base: "main", Changes: []change{}}
	for i := 0; i < n; i++ {
		r.Changes = append(r.Changes, change{Action: deleted, APIVersion: "v1", Kind: "ConfigMap", Namespace: "apps", Name: "cm-" + string(rune('a'+i%26)) + strings.Repeat("x", i/26), WhatChanged: "deleted"})
	}
	return r
}

// The row search keeps the most rows that fit, including a row count whose
// comment is exactly the budget, and including all but the last row.
func TestSummaryTableKeepsTheMostRowsThatFitToTheByte(t *testing.T) {
	r := deletedRowsReport(60)
	for _, tc := range []struct {
		budget, rows int
	}{
		{638, 2},
		{639, 3}, // exactly the budget
		{3925, 58},
		{3926, 59}, // all but the last row, exactly the budget
		{3957, 59},
		{3958, 60},
	} {
		t.Run(fmt.Sprint(tc.budget), func(t *testing.T) {
			posted, _ := renderReport(r, commentLimits{bytes: tc.budget})
			require.LessOrEqual(t, len(posted), tc.budget)
			require.Equal(t, tc.rows, strings.Count(posted, "| 🔴 deleted |"))
		})
	}
}

// When the comment has no room for a drain entry, the Drain safety section
// says how many workloads have no PodDisruptionBudget, and how many the full
// report lists when the 200-workload report limit applies. There is no extra
// blank line under the heading.
func TestDrainSectionWithNoEntriesNamesTheWorkloads(t *testing.T) {
	for _, tc := range []struct {
		name            string
		listed, omitted int
		want            string
	}{
		{"one", 1, 0, "### Drain safety\n\n1 workload has no PodDisruptionBudget.\n"},
		{"sixty", 60, 0, "### Drain safety\n\n60 workloads have no PodDisruptionBudget.\n"},
		{"capped", 200, 800, "### Drain safety\n\n1000 workloads have no PodDisruptionBudget. The full report lists 200.\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := drainFixtureReport(liveOffline, tc.listed)
			r.Drain.Omitted = tc.omitted
			section := renderDrain(r, 0)
			require.Contains(t, section, tc.want)
			require.NotContains(t, section, "### Drain safety\n\n\n")
		})
	}
}
