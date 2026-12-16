package cli_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// reachableClusterConfig returns a kubeconfig for a fake API server that
// answers the read-only probe.
func reachableClusterConfig(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"gitVersion":"v1.29.4"}`)
	}))
	t.Cleanup(server.Close)
	return liveConfig(t, server.URL, "")
}

// End to end, a connected live check words the zero-disruption line "is not
// checked yet", and an offline run says the check is skipped in offline mode.
func TestDrainSkippedLineFollowsTheLiveStatusEndToEnd(t *testing.T) {
	// The connected run keeps HelmRelease changes from the base diff, but
	// replaces Kustomization changes with the fake cluster's empty live diff.
	diff := strings.ReplaceAll(manyHAWorkloads(3), `"kind":"Kustomization"`, `"kind":"HelmRelease"`)
	for _, tc := range []struct {
		name, want, notWant string
		args                []string
	}{
		{"offline", "needs live status and is skipped in offline mode.", "is not checked yet.", nil},
		{"connected", "is not checked yet.", "offline mode.", []string{"--mode", "auto", "--kubeconfig", reachableClusterConfig(t)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, dir := runRollout(t, diff, flateResult{stdout: "[]"}, tc.args...)
			for _, file := range []string{"comment.md", "report-full.md"} {
				section := drainSection(t, readFile(t, filepath.Join(dir, file)))
				require.Contains(t, section, tc.want, file)
				require.NotContains(t, section, tc.notWant, file)
			}
		})
	}
}
