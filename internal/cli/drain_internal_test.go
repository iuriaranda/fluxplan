package cli

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func drainFixtureReport(live string, count int) report {
	drain := &drainReport{MissingPDB: []drainWorkload{}, live: live == liveOK}
	for i := 0; i < count; i++ {
		drain.MissingPDB = append(drain.MissingPDB, drainWorkload{"Deployment", "apps", "app-" + string(rune('a'+i%26)) + strings.Repeat("x", i/26), 2})
	}
	return report{Status: "ok", Live: liveCheck{Status: live}, Drain: drain, Changes: []change{}}
}

func TestDrainSkippedLineIsWordedByMode(t *testing.T) {
	offline := renderDrain(drainFixtureReport(liveOffline, 1), drainCommentLimit)
	require.Contains(t, offline, "needs live status and is skipped in offline mode.")
	require.NotContains(t, offline, "not checked yet")

	live := renderDrain(drainFixtureReport(liveOK, 1), drainCommentLimit)
	require.Contains(t, live, "(disruptionsAllowed: 0) is not checked yet.")
	require.NotContains(t, live, "offline mode")
}

// Validation findings compete with the drain section for the budget. The
// validation summary must leave room for the drain section.
func TestDrainBudgetReserveKeepsDrainEntriesBesideValidationFindings(t *testing.T) {
	r := drainFixtureReport(liveOffline, 3)
	v := &validationReport{Checked: 40, Invalid: 40}
	for i := 0; i < 40; i++ {
		v.Errors = append(v.Errors, validationError{Kind: "Deployment", Namespace: "apps", Name: fmt.Sprintf("app-%d", i), Path: "spec.replicas", Message: strings.Repeat("bad ", 20)})
	}
	r.Validation = v
	for _, budget := range []int{655, 670, 690, 700} {
		posted, _ := renderReport(r, commentLimits{bytes: budget})
		require.Positive(t, strings.Count(posted, "and no PodDisruptionBudget"), "budget %d", budget)
	}
}

// The rollout section is fitted before the drain section. Its room must leave
// space for the drain entries.
func TestDrainBudgetReserveKeepsDrainEntriesBesideTheRolloutSection(t *testing.T) {
	r := drainFixtureReport(liveOffline, 3)
	roll := &rolloutReport{Workloads: []rolloutWorkload{}}
	for i := 0; i < 8; i++ {
		roll.Workloads = append(roll.Workloads, rolloutWorkload{Action: "rolls", Kind: "Deployment", Namespace: "apps", Name: fmt.Sprintf("w-%d", i), Strategy: "RollingUpdate"})
	}
	r.Rollout = roll
	for _, budget := range []int{610, 640, 670, 690, 700} {
		posted, _ := renderReport(r, commentLimits{bytes: budget})
		require.Positive(t, strings.Count(posted, "and no PodDisruptionBudget"), "budget %d", budget)
	}
}
