package cli_test

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDrainSafetyLiveStatusEndToEnd(t *testing.T) {
	const offline = "(disruptionsAllowed: 0) needs live status and is skipped in offline mode."
	const connected = "⚠️ PodDisruptionBudget `fixture/blocked` allows no disruptions (disruptionsAllowed: 0)"

	checkReports := func(t *testing.T, dir, want string, excluded ...string) {
		t.Helper()
		for _, file := range []string{"comment.md", "report-full.md"} {
			section := drainSection(t, readFile(t, filepath.Join(dir, file)))
			require.Contains(t, section, want, file)
			for _, notWant := range excluded {
				require.NotContains(t, section, notWant, file)
			}
		}
	}

	t.Run("offline", func(t *testing.T) {
		_, dir := runRollout(t, manyHAWorkloads(3), flateResult{stdout: "[]"})
		checkReports(t, dir, offline, "is not checked yet.")
	})

	t.Run("connected", func(t *testing.T) {
		api := newFakeAPI(t, map[string]object{
			"pdbList": {"kind": "PodDisruptionBudgetList", "apiVersion": "policy/v1", "items": []object{
				{"metadata": object{"name": "blocked"}, "status": object{"disruptionsAllowed": 0}},
				{"metadata": object{"name": "available"}, "status": object{"disruptionsAllowed": 1}},
				{"metadata": object{"name": "pending"}},
			}},
			"deployments/fixture/web": stored(withDefaults(deployment(1)), "5"),
		})
		run := runLive(t, api, owned(apps, deployment(2)))
		require.Zero(t, run.code, run.stderr)
		require.Len(t, run.changes.Changes, 1)
		require.Equal(t, "changed", run.changes.Changes[0].Action)
		checkReports(t, run.dir, connected, "fixture/available", "fixture/pending", "offline mode.", "is not checked yet")
	})
	t.Run("read failed", func(t *testing.T) {
		api := newFakeAPI(t, map[string]object{"deployments/fixture/web": stored(withDefaults(deployment(1)), "5")})
		run := runLive(t, api, owned(apps, deployment(2)))
		require.Zero(t, run.code, run.stderr)
		checkReports(t, run.dir, "Could not read live PodDisruptionBudgets in `fixture`", "is not checked yet")
	})
}
