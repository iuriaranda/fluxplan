package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRolloutMarkdownKind(t *testing.T) {
	r := report{Rollout: &rolloutReport{
		Summary:   rolloutSummary{New: 1},
		Workloads: []rolloutWorkload{{Kind: "**Kind**", Namespace: "apps", Name: "api", Action: "new"}},
	}}
	require.Contains(t, renderRollout(r, rolloutFullLimit), "- 🆕 `**Kind**` `apps/api` new")
}

func TestRolloutLookupOutputLimit(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	binary := filepath.Join(dir, "flate")
	originalLimit := rolloutLookupLimit
	require.EqualValues(t, 64<<20, originalLimit)
	rolloutLookupLimit = 128
	t.Cleanup(func() { rolloutLookupLimit = originalLimit })
	finished := filepath.Join(dir, "finished")
	// A valid array followed by whitespace exercises the cap even after
	// decoding completes. exec keeps the recorded PID on the writer.
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s' \"$$\" > '%s'\nexec awk 'BEGIN { print \"[]\"; for (i=0; i<1023; i++) s=s \" \"; for (i=0; i<2048; i++) print s } END { print \"finished\" > ARGV[1] }' '%s'\n", pidFile, finished)
	require.NoError(t, os.WriteFile(binary, []byte(script), 0o700))
	r := report{Status: "ok", Changes: []change{{
		Action: created, APIVersion: "apps/v1", Kind: "Deployment", Name: "api", workload: &workloadPair{},
	}}}
	checkRollout(binary, dir, false, []string{"PATH=" + os.Getenv("PATH")}, nil, &r)
	pidText, err := os.ReadFile(pidFile)
	require.NoError(t, err)
	pid, err := strconv.Atoi(string(pidText))
	require.NoError(t, err)
	require.ErrorIs(t, syscall.Kill(pid, 0), syscall.ESRCH, "lookup child must be reaped")
	require.NoFileExists(t, finished, "lookup child must be killed before finishing its output")
	require.Equal(t, "partial", r.Status)
	require.Equal(t, "Rollout checks could not read PersistentVolumeClaims and Flux owners: flate output exceeded the lookup limit.", r.RolloutWarning)
}
