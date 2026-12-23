package cli

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

var overBudgetNotes = []string{
	"\n_The Details section was omitted to keep the comment short. See `report-full.md` in the workflow artifact for every diff._\n",
	"\n_Details omitted. See `report-full.md` in the workflow artifact._\n",
	"\n_Details omitted._\n",
}

// fixedPartsBytes is the size of the posted comment with no table rows, no
// validation findings and the shortest rollout and drain sections, without
// the note fitReport adds when the summary is over budget.
func fixedPartsBytes(r report) int {
	posted, _ := renderReport(r, commentLimits{bytes: 0})
	for _, tail := range overBudgetNotes {
		posted = strings.TrimSuffix(posted, tail)
	}
	if i := strings.LastIndex(posted, "\n_The summary exceeds the "); i >= 0 {
		posted = posted[:i]
	}
	return len(posted)
}

// The ranges follow a randomized budget check: up to 399 changed rows and
// budgets up to 20,000 bytes.
func randomBudgetReport(rng *rand.Rand) report {
	pieces := []string{"a", "漢", "🌱", "xyz-"}
	word := func() string { return strings.Repeat(pieces[rng.Intn(len(pieces))], 1+rng.Intn(30)) }
	r := report{Status: "ok", Base: "main", Changes: []change{}}
	if rng.Intn(5) == 0 {
		r.Base = ""
	}
	for i := 0; i < rng.Intn(400); i++ {
		r.Changes = append(r.Changes, change{Action: []action{created, changed, deleted}[rng.Intn(3)], APIVersion: "apps/v1", Kind: "Deployment", Namespace: "apps", Name: fmt.Sprintf("app-%02d-%s", i, word()), WhatChanged: "added"})
	}
	if rng.Intn(4) != 0 {
		v := &validationReport{Checked: 30, Invalid: 30}
		for i := 0; i < rng.Intn(30); i++ {
			v.Errors = append(v.Errors, validationError{Kind: "ConfigMap", Namespace: "apps", Name: fmt.Sprintf("cm-%d-%s", i, word()), Path: "data.x", Message: "invalid " + word()})
		}
		r.Validation = v
	}
	if rng.Intn(3) != 0 {
		d := &drainReport{MissingPDB: []drainWorkload{}}
		n := rng.Intn(300)
		for i := 0; i < min(n, drainFullLimit); i++ {
			d.MissingPDB = append(d.MissingPDB, drainWorkload{"Deployment", "apps", fmt.Sprintf("d-%d-%s", i, word()), 2, ""})
		}
		d.Omitted = n - len(d.MissingPDB)
		r.Drain = d
	}
	if rng.Intn(3) != 0 {
		roll := &rolloutReport{}
		for i := 0; i < rng.Intn(40); i++ {
			roll.Workloads = append(roll.Workloads, rolloutWorkload{Action: "rolls", Kind: "Deployment", Namespace: "apps", Name: fmt.Sprintf("w-%d-%s", i, word()), Strategy: "RollingUpdate"})
		}
		roll.Summary.Rolls = len(roll.Workloads)
		r.Rollout = roll
	}
	return r
}

// Whenever the fixed parts of the comment fit the budget, the posted comment
// fits it too.
func TestRandomBudgetsFitWhenTheFixedPartsFit(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	checked := 0
	for i := 0; i < 150; i++ {
		r := randomBudgetReport(rng)
		fixed := fixedPartsBytes(r)
		for b := 200; b <= 20000; b += 150 + rng.Intn(900) {
			posted, _ := renderReport(r, commentLimits{bytes: b})
			if fixed <= b {
				checked++
				require.LessOrEqual(t, len(posted), b, "report %d: fixed parts %d", i, fixed)
			}
		}
	}
	require.Greater(t, checked, 1000)
}
