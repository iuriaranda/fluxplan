package cli_test

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDrainSkippedLineFollowsTheLiveStatusEndToEnd(t *testing.T) {
	const offline = "(disruptionsAllowed: 0) needs live status and is skipped in offline mode."
	const connected = "(disruptionsAllowed: 0) is not checked yet."

	checkReports := func(t *testing.T, dir, want, notWant string) {
		t.Helper()
		for _, file := range []string{"comment.md", "report-full.md"} {
			section := drainSection(t, readFile(t, filepath.Join(dir, file)))
			require.Contains(t, section, want, file)
			require.NotContains(t, section, notWant, file)
		}
	}

	t.Run("offline", func(t *testing.T) {
		_, dir := runRollout(t, manyHAWorkloads(3), flateResult{stdout: "[]"})
		checkReports(t, dir, offline, "is not checked yet.")
	})

	t.Run("connected", func(t *testing.T) {
		api := newFakeAPI(t, map[string]object{
			"deployments/fixture/web": stored(withDefaults(deployment(1)), "5"),
		})
		run := runLive(t, api, owned(apps, deployment(2)))
		require.Zero(t, run.code, run.stderr)
		require.Len(t, run.changes.Changes, 1)
		require.Equal(t, "changed", run.changes.Changes[0].Action)
		checkReports(t, run.dir, connected, "offline mode.")
	})
}
