package cli

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func drainFixtureReport(live string, count int) report {
	drain := &drainReport{MissingPDB: []drainWorkload{}}
	for i := 0; i < count; i++ {
		drain.MissingPDB = append(drain.MissingPDB, drainWorkload{"Deployment", "apps", "app-" + string(rune('a'+i%26)) + strings.Repeat("x", i/26), 2, ""})
	}
	return report{Status: "ok", Live: liveCheck{Status: live}, Drain: drain, Changes: []change{}}
}

func TestDrainSkippedLineIsWordedByMode(t *testing.T) {
	offline := renderDrain(drainFixtureReport(liveOffline, 1), drainCommentLimit)
	require.Contains(t, offline, "needs live status and is skipped in offline mode.")
	require.NotContains(t, offline, "not checked yet")

	live := renderDrain(drainFixtureReport(liveOK, 1), drainCommentLimit)
	require.Contains(t, live, "No live PodDisruptionBudget reported zero allowed disruptions.")
	require.NotContains(t, live, "offline mode")
	fallback := renderDrain(drainFixtureReport(liveFallback, 1), drainCommentLimit)
	require.Contains(t, fallback, "fell back to offline mode")
}

// Validation findings are failures, so they get room before the drain section.
// Recorded repro: 24 invalid ConfigMaps and 60 changed HA Deployments at a
// 9000-byte budget must keep validation findings in the comment.
func TestValidationFindingsGetRoomBeforeDrainSafety(t *testing.T) {
	r := drainFixtureReport(liveOffline, 60)
	r.Base = "main"
	for i := 0; i < 60; i++ {
		r.Changes = append(r.Changes, change{Action: created, APIVersion: "apps/v1", Kind: "Deployment", Namespace: "apps", Name: fmt.Sprintf("app-%02d", i), WhatChanged: "added"})
	}
	v := &validationReport{Checked: 24, Invalid: 24}
	for i := 0; i < 24; i++ {
		v.Errors = append(v.Errors, validationError{Kind: "ConfigMap", Namespace: "apps", Name: fmt.Sprintf("cm-%d", i), Path: "data.x", Message: "invalid type"})
	}
	r.Validation = v
	for _, budget := range []int{9000, 6000, 5000, 4500, 4250, 1800} {
		posted, _ := renderReport(r, commentLimits{bytes: budget})
		require.Positive(t, strings.Count(posted, "invalid type"), "budget %d", budget)
		require.LessOrEqual(t, len(posted), budget, "budget %d", budget)
	}
}

// Rollout entries come before drain entries. The rollout section's room
// reserves only the shortest drain section, so the drain heading and its
// skipped-check line stay, and drain entries use what rollout leaves.
func TestRolloutEntriesComeBeforeDrainEntries(t *testing.T) {
	r := drainFixtureReport(liveOffline, 3)
	roll := &rolloutReport{Workloads: []rolloutWorkload{}}
	for i := 0; i < 8; i++ {
		roll.Workloads = append(roll.Workloads, rolloutWorkload{Action: "rolls", Kind: "Deployment", Namespace: "apps", Name: fmt.Sprintf("w-%d", i), Strategy: "RollingUpdate"})
	}
	r.Rollout = roll
	for _, budget := range []int{610, 640, 670, 690, 700, 900} {
		posted, _ := renderReport(r, commentLimits{bytes: budget})
		require.LessOrEqual(t, len(posted), budget, "budget %d", budget)
		require.Contains(t, posted, "### Drain safety", "budget %d", budget)
		require.Contains(t, posted, drainSkippedOffline, "budget %d", budget)
	}
	posted, _ := renderReport(r, commentLimits{bytes: 700})
	require.Positive(t, strings.Count(posted, "- 🔄 Deployment"))
	require.Zero(t, strings.Count(posted, "and no PodDisruptionBudget"))
}
