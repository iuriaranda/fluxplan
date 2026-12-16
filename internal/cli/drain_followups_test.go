package cli_test

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func manyHAWorkloads(count int) string {
	rows := make([]string, count)
	for i := range rows {
		name := fmt.Sprintf("app-%03d", i)
		rows[i] = rolloutRow("Deployment", name, "added", "null", deploymentObject(2, name))
	}
	return rolloutDiff(strings.Join(rows, ","))
}

func TestDrainSafetyCapsTheListAndKeepsTheCommentUnderTheLimit(t *testing.T) {
	for _, tc := range []struct {
		count, comment, full int
	}{
		// With 700 rows the summary table is shortened to fit the budget, and
		// the drain list still gets no room. The comment fits.
		{700, 0, 200},
		{250, 20, 200},
	} {
		t.Run(strconv.Itoa(tc.count), func(t *testing.T) {
			_, dir := runRollout(t, manyHAWorkloads(tc.count), flateResult{stdout: "[]"})
			comment := readFile(t, filepath.Join(dir, "comment.md"))
			full := readFile(t, filepath.Join(dir, "report-full.md"))
			require.LessOrEqual(t, len(comment), 60000)
			require.Equal(t, tc.comment, strings.Count(drainSection(t, comment), "and no PodDisruptionBudget"))
			section := drainSection(t, comment)
			if tc.comment == 0 {
				require.Contains(t, section, fmt.Sprintf("### Drain safety\n\n%d workloads have no PodDisruptionBudget. The full report lists %d.\n", tc.count, tc.full))
				require.NotContains(t, section, "\n\n\n")
			} else {
				require.Contains(t, section, fmt.Sprintf("and %d more in the full report", tc.count-tc.comment))
			}
			require.Equal(t, tc.full, strings.Count(drainSection(t, full), "and no PodDisruptionBudget"))
			require.Contains(t, drainSection(t, full), fmt.Sprintf("and %d more\n", tc.count-tc.full))
			require.Contains(t, readFile(t, filepath.Join(dir, "changes.json")), fmt.Sprintf(`"omittedMissingPodDisruptionBudget":%d`, tc.count-tc.full))
			var data struct {
				Drain struct {
					Missing []json.RawMessage `json:"missingPodDisruptionBudget"`
				} `json:"drainSafety"`
			}
			require.NoError(t, json.Unmarshal([]byte(readFile(t, filepath.Join(dir, "changes.json"))), &data))
			require.Len(t, data.Drain.Missing, 200, "changes.json lists at most 200 workloads")
		})
	}
}

func TestDrainSafetyIsInTheFullReport(t *testing.T) {
	diff := rolloutDiff(rolloutRow("Deployment", "api", "changed", deploymentObject(2, "api"), deploymentObject(3, "api")))
	_, dir := runRollout(t, diff, flateResult{stdout: "[]"})
	require.Contains(t, readFile(t, filepath.Join(dir, "report-full.md")), "### Drain safety\n")
}

func TestDrainSafetySortsWorkloadsByKindNamespaceAndName(t *testing.T) {
	row := func(kind, name string) string {
		return rolloutRow(kind, name, "added", "null", deploymentObject(2, name))
	}
	// The diff orders rows by owner first, so the owners below put the
	// StatefulSet before the Deployments and only the drain sort fixes that.
	owned := func(owner, kind, name string) string {
		return strings.Replace(row(kind, name), `"name":"apps"}`, `"name":"`+owner+`"}`, 1)
	}
	diff := rolloutDiff(strings.Join([]string{owned("a-owner", "StatefulSet", "b"), owned("z-owner", "Deployment", "c"), owned("z-owner", "Deployment", "a")}, ","))
	_, dir := runRollout(t, diff, flateResult{stdout: "[]"})
	section := drainSection(t, readFile(t, filepath.Join(dir, "comment.md")))
	a, c, b := strings.Index(section, "apps/a`"), strings.Index(section, "apps/c`"), strings.Index(section, "apps/b`")
	require.True(t, a >= 0 && a < c && c < b, section)
}

// Kubernetes NotIn matches a pod that has no such label, so the PDB covers it.
func TestDrainSafetyNotInMatchesAPodWithoutTheKey(t *testing.T) {
	diff := rolloutDiff(rolloutRow("Deployment", "api", "changed", deploymentObject(2, "api"), deploymentObject(3, "api")))
	lookup := `[{"kind":"PodDisruptionBudget","metadata":{"namespace":"apps","name":"p"},"spec":{"selector":{"matchExpressions":[{"key":"tier","operator":"NotIn","values":["cache"]}]}}}]`
	_, dir := runRollout(t, diff, flateResult{stdout: lookup})
	require.NotContains(t, drainSection(t, readFile(t, filepath.Join(dir, "comment.md"))), "⚠️ Deployment `apps/api` has")
}

// Kubernetes matchLabels needs the key to be present, even when the value is empty.
func TestDrainSafetyEmptyMatchLabelNeedsTheKey(t *testing.T) {
	diff := rolloutDiff(rolloutRow("Deployment", "api", "changed", deploymentObject(2, "api"), deploymentObject(3, "api")))
	_, dir := runRollout(t, diff, flateResult{stdout: "[" + pdb("apps", "p", `"tier":""`) + "]"})
	require.Contains(t, drainSection(t, readFile(t, filepath.Join(dir, "comment.md"))), "⚠️ Deployment `apps/api` has 3 replicas and no PodDisruptionBudget")
}

func TestDrainSafetyEmptyListIsAnEmptyArrayInJSON(t *testing.T) {
	diff := rolloutDiff(rolloutRow("Deployment", "api", "changed", deploymentObject(2, "api"), deploymentObject(3, "api")))
	_, dir := runRollout(t, diff, flateResult{stdout: "[" + pdb("apps", "api", `"app":"api"`) + "]"})
	require.Contains(t, readFile(t, filepath.Join(dir, "changes.json")), `"missingPodDisruptionBudget":[]`)
}

func TestDrainSafetySkippedLineIsShownWhenTheLookupFailed(t *testing.T) {
	diff := rolloutDiff(rolloutRow("Deployment", "api", "changed", deploymentObject(2, "api"), deploymentObject(3, "api")))
	_, dir := runRollout(t, diff, flateResult{stderr: "x", code: 1})
	require.Contains(t, drainSection(t, readFile(t, filepath.Join(dir, "comment.md"))), "disruptionsAllowed: 0")
}

func TestDrainSafetyFailedLookupOnReplicasOnlyChangeKeepsStatusOK(t *testing.T) {
	diff := rolloutDiff(rolloutRow("Deployment", "api", "changed", deploymentObject(2, "api"), deploymentObject(3, "api")))
	got, dir := runRollout(t, diff, flateResult{stderr: "x", code: 1})
	require.Equal(t, "ok", got.Status)
	require.Empty(t, got.RolloutWarning)
	require.Contains(t, drainSection(t, readFile(t, filepath.Join(dir, "comment.md"))), "PodDisruptionBudgets could not be read")
}

func TestDrainSafetyFailedLookupOnARolloutStillSetsPartial(t *testing.T) {
	old, next := rolloutTemplates(`"strategy":{"type":"Recreate"},`, `"containers":[{"name":"api"}]`)
	got, _ := runRollout(t, rolloutDiff(rolloutRow("Deployment", "api", "changed", old, next)), flateResult{stderr: "x", code: 1})
	require.Equal(t, "partial", got.Status)
}
