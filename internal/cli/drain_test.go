package cli_test

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func deploymentObject(replicas int, label string) string {
	return `{"spec":{"replicas":` + strconv.Itoa(replicas) + `,"template":{"metadata":{"labels":{"app":"` + label + `"}},"spec":{"containers":[{"name":"api","image":"api:2"}]}}}}`
}

func pdb(namespace, name, matchLabels string) string {
	return `{"kind":"PodDisruptionBudget","metadata":{"namespace":"` + namespace + `","name":"` + name + `"},"spec":{"selector":{"matchLabels":{` + matchLabels + `}}}}`
}

func TestDrainSafetyListsHAWorkloadWithoutPDB(t *testing.T) {
	diff := rolloutDiff(rolloutRow("Deployment", "api", "changed", deploymentObject(2, "api"), deploymentObject(2, "api-v2")))
	_, dir := runRollout(t, diff, flateResult{stdout: "[]"})
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	require.Contains(t, comment, "### Drain safety\n")
	require.Contains(t, comment, "⚠️ Deployment `apps/api` has 2 replicas and no PodDisruptionBudget")
	require.Contains(t, comment, "The check for a PodDisruptionBudget that allows no disruptions (disruptionsAllowed: 0) needs live status and is skipped in offline mode.")
	require.Less(t, strings.Index(comment, "### Rollout impact"), strings.Index(comment, "### Drain safety"))
}

func TestDrainSafetySkipsWorkloadsCoveredByAPDB(t *testing.T) {
	diff := rolloutDiff(rolloutRow("Deployment", "api", "changed", deploymentObject(2, "api"), deploymentObject(2, "api-v2")))
	lookup := "[" + pdb("apps", "api", `"app":"api-v2"`) + "]"
	_, dir := runRollout(t, diff, flateResult{stdout: lookup})
	require.NotContains(t, readFile(t, filepath.Join(dir, "comment.md")), "no PodDisruptionBudget")
}

func TestDrainSafetyIgnoresPDBInAnotherNamespaceAndSingleReplica(t *testing.T) {
	diff := rolloutDiff(rolloutRow("Deployment", "api", "changed", deploymentObject(2, "api"), deploymentObject(3, "api")) + "," +
		rolloutRow("Deployment", "solo", "added", "null", deploymentObject(1, "solo")))
	_, dir := runRollout(t, diff, flateResult{stdout: "[" + pdb("other", "api", `"app":"api"`) + "]"})
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	require.Contains(t, comment, "⚠️ Deployment `apps/api` has 3 replicas and no PodDisruptionBudget")
	require.NotContains(t, comment, "Deployment `apps/solo` has")
}

func TestDrainSafetyKeepsExitCodeZero(t *testing.T) {
	repo := fixtureRepo(t)
	diff := rolloutDiff(rolloutRow("Deployment", "api", "changed", deploymentObject(2, "api"), deploymentObject(2, "api-v2")))
	fake := fakeFlateWithBase(t, repo, flateResult{}, flateResult{stdout: diff}, flateResult{stdout: "[]"}, flateResult{stdout: "[]"}, baseFlateResults{rollout: flateResult{stdout: "[]"}})
	code, outputs := runPlaceholder(t, repo, fake, "--base", "main")
	require.Zero(t, code, outputs[1])
	require.Contains(t, outputs[2], "### Drain safety")
}

func drainSection(t *testing.T, comment string) string {
	t.Helper()
	start := strings.Index(comment, "### Drain safety")
	require.GreaterOrEqual(t, start, 0, comment)
	rest := comment[start:]
	if end := strings.Index(rest, "### Live checks"); end >= 0 {
		rest = rest[:end]
	}
	return rest
}

func TestDrainSafetySelectorForms(t *testing.T) {
	changed := func(replicas int) string {
		return rolloutDiff(rolloutRow("Deployment", "api", "changed", deploymentObject(replicas, "api"), deploymentObject(replicas+1, "api")))
	}
	for _, tc := range []struct {
		name, lookup string
		missing      bool
	}{
		{"matchLabels", "[" + pdb("apps", "p", `"app":"api"`) + "]", false},
		{"empty selector matches every pod", `[{"kind":"PodDisruptionBudget","metadata":{"namespace":"apps","name":"p"},"spec":{"selector":{}}}]`, false},
		{"null selector matches no pod", `[{"kind":"PodDisruptionBudget","metadata":{"namespace":"apps","name":"p"},"spec":{}}]`, true},
		{"other label", "[" + pdb("apps", "p", `"app":"web"`) + "]", true},
		{"In", `[{"kind":"PodDisruptionBudget","metadata":{"namespace":"apps","name":"p"},"spec":{"selector":{"matchExpressions":[{"key":"app","operator":"In","values":["web","api"]}]}}}]`, false},
		{"NotIn", `[{"kind":"PodDisruptionBudget","metadata":{"namespace":"apps","name":"p"},"spec":{"selector":{"matchExpressions":[{"key":"app","operator":"NotIn","values":["api"]}]}}}]`, true},
		{"Exists", `[{"kind":"PodDisruptionBudget","metadata":{"namespace":"apps","name":"p"},"spec":{"selector":{"matchExpressions":[{"key":"app","operator":"Exists"}]}}}]`, false},
		{"DoesNotExist", `[{"kind":"PodDisruptionBudget","metadata":{"namespace":"apps","name":"p"},"spec":{"selector":{"matchExpressions":[{"key":"app","operator":"DoesNotExist"}]}}}]`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, dir := runRollout(t, changed(2), flateResult{stdout: tc.lookup})
			section := drainSection(t, readFile(t, filepath.Join(dir, "comment.md")))
			if tc.missing {
				require.Contains(t, section, "no PodDisruptionBudget")
			} else {
				require.NotContains(t, section, "no PodDisruptionBudget")
				require.Contains(t, section, "Every changed or new workload with more than one replica has a PodDisruptionBudget.")
			}
		})
	}
}

func TestDrainSafetyIgnoresDeletedWorkloadsAndDaemonSets(t *testing.T) {
	diff := rolloutDiff(rolloutRow("Deployment", "gone", "removed", deploymentObject(3, "gone"), "null") + "," +
		rolloutRow("DaemonSet", "agent", "added", "null", `{"spec":{"template":{"metadata":{"labels":{"app":"agent"}}}}}`))
	_, dir := runRollout(t, diff, flateResult{stdout: "[]"})
	require.NotContains(t, readFile(t, filepath.Join(dir, "comment.md")), "### Drain safety")
}

func TestDrainSafetyReportsUnavailableLookup(t *testing.T) {
	diff := rolloutDiff(rolloutRow("Deployment", "api", "changed", deploymentObject(2, "api"), deploymentObject(3, "api")))
	_, dir := runRollout(t, diff, flateResult{stderr: "private-renderer-diagnostics", code: 1})
	section := drainSection(t, readFile(t, filepath.Join(dir, "comment.md")))
	require.Contains(t, section, "⚠️ PodDisruptionBudgets could not be read, so missing PodDisruptionBudgets are not listed.")
	require.NotContains(t, section, "no PodDisruptionBudget\n")
	require.NotContains(t, section, "private-renderer-diagnostics")
}

func TestDrainSafetyIsInChangesJSON(t *testing.T) {
	diff := rolloutDiff(rolloutRow("Deployment", "api", "changed", deploymentObject(2, "api"), deploymentObject(3, "api")))
	_, dir := runRollout(t, diff, flateResult{stdout: "[]"})
	require.Contains(t, readFile(t, filepath.Join(dir, "changes.json")), `"drainSafety":{"missingPodDisruptionBudget":[{"kind":"Deployment","namespace":"apps","name":"api","replicas":3}]}`)
}

func TestDrainSafetyUnchangedWorkloadPDB(t *testing.T) {
	old := pdb("apps", "budget", `"app":"api"`)
	other := pdb("apps", "budget", `"app":"other"`)
	backup := pdb("apps", "backup", `"app":"api"`)
	for _, tc := range []struct {
		name, status, before, after, surviving, reason string
	}{
		{"removed", "removed", old, "null", "", "PDB removed"},
		{"selector changed", "changed", old, other, other, "PDB selector changed"},
		{"added", "added", "null", old, old, ""},
		{"unchanged", "", old, old, old, ""},
		{"unrelated PDB edit", "changed", old, strings.Replace(old, `"selector":`, `"minAvailable":1,"selector":`, 1), old, ""},
		{"surviving coverage", "removed", old, "null", backup, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := ""
			if tc.status != "" {
				rows = strings.Replace(rolloutRow("PodDisruptionBudget", "budget", tc.status, tc.before, tc.after), "apps/v1", "policy/v1", 1)
			}
			workload := func(kind, namespace, name, label string, replicas int) string {
				return `{"kind":"` + kind + `","metadata":{"namespace":"` + namespace + `","name":"` + name + `"},` + deploymentObject(replicas, label)[1:]
			}
			resources := []string{
				workload("Deployment", "apps", "api", "api", 2),
				workload("StatefulSet", "apps", "database", "api", 3),
				workload("Deployment", "apps", "solo", "api", 1),
				workload("Deployment", "other", "foreign", "api", 2),
				workload("Deployment", "apps", "unprotected", "worker", 2),
			}
			if tc.surviving != "" {
				resources = append(resources, tc.surviving)
			}
			_, dir := runRollout(t, rolloutDiff(rows), flateResult{stdout: "[" + strings.Join(resources, ",") + "]"})
			comment := readFile(t, filepath.Join(dir, "comment.md"))
			if tc.reason == "" {
				require.NotContains(t, comment, "### Drain safety")
				return
			}
			section := drainSection(t, comment)
			require.Contains(t, section, "Deployment `apps/api` has 2 replicas and no PodDisruptionBudget ("+tc.reason+")")
			require.Contains(t, section, "StatefulSet `apps/database` has 3 replicas and no PodDisruptionBudget ("+tc.reason+")")
			require.NotContains(t, section, "other/foreign")
			require.NotContains(t, section, "apps/solo")
			require.NotContains(t, section, "apps/unprotected")
		})
	}
}
