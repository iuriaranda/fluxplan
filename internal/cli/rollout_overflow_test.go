package cli_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// GitHub rejects comments over 65,536 bytes. The rendered diff table alone can
// pass the 60,000-byte budget, and the rollout section must not add to it.
func TestRolloutCommentStaysUnderGitHubLimitWhenTableFillsBudget(t *testing.T) {
	old, next := rolloutTemplates("", `"containers":[{"name":"api","image":"example:before","readinessProbe":{}}]`)
	next = strings.Replace(next, "example:before", "example:after", 1)
	rows := make([]string, 0, 400)
	for i := range 400 {
		rows = append(rows, rolloutRow("Deployment", fmt.Sprintf("api-%03d-%s", i, strings.Repeat("x", 62)), "changed", old, next))
	}
	got, dir := runRollout(t, rolloutDiff(strings.Join(rows, ",")), flateResult{stdout: "[]"})
	require.Equal(t, 400, got.Rollout.Summary["rolls"])
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	full := readFile(t, filepath.Join(dir, "report-full.md"))
	require.Greater(t, len(comment), 60000, "the table must overflow the budget for this test to mean anything")
	require.Less(t, len(comment), 65536)
	require.Contains(t, comment, "### Rollout impact\n\n400 will roll")
	require.Contains(t, comment, "All 200 workloads are in the full report.")
	require.Contains(t, comment, "200 workloads omitted by the 200-workload report limit.")
	require.Zero(t, strings.Count(comment, "- 🔄 Deployment"))
	require.Equal(t, 200, strings.Count(full, "- 🔄 Deployment"))
}
