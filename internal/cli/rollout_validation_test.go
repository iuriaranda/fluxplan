package cli_test

import (
	"bytes"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/iuriaranda/fluxplan/internal/cli"
	"github.com/stretchr/testify/require"
)

// Validation findings and the rollout section share one comment budget.
func TestValidationAndRolloutShareTheCommentBudget(t *testing.T) {
	var build strings.Builder
	for i := range 24 {
		fmt.Fprintf(&build, "---\n%s", strings.Replace(invalidConfigMap, "example", fmt.Sprintf("config-%02d", i), 1))
	}
	for _, tc := range []struct {
		budget                   int
		findings, rollouts       bool
		findingsAtLeast, entries int
	}{
		{budget: 60000, findings: true, rollouts: true, findingsAtLeast: 20, entries: 20},
		{budget: 9000, findings: true, rollouts: true, findingsAtLeast: 1, entries: 1},
		{budget: 7000, findings: true, rollouts: true},
	} {
		t.Run(fmt.Sprint(tc.budget), func(t *testing.T) {
			repo := fixtureRepo(t)
			fake := fakeFlateWithResults(t, repo, flateResult{}, flateResult{stdout: rolloutDiffOf(60)}, flateResult{stdout: "[]"}, flateResult{stdout: "[]"},
				flateResult{stdout: build.String()}, baseFlateResults{rollout: flateResult{stdout: "[]"}})
			dir := t.TempDir()
			var stdout, stderr bytes.Buffer
			code := cli.Run([]string{"--path", repo, "--base", "main", "--flate", fake.path, "--output-dir", dir, "--schema-location", schemaMirror, "--max-comment-bytes", fmt.Sprint(tc.budget)}, nil, &stdout, &stderr)
			require.Equal(t, 1, code, stderr.String())
			comment := readFile(t, filepath.Join(dir, "comment.md"))
			full := readFile(t, filepath.Join(dir, "report-full.md"))
			require.Contains(t, comment, "❌ 24 resources checked, 24 invalid, 0 skipped (no schema)")
			require.Contains(t, comment, "### Rollout impact\n\n60 will roll")
			require.GreaterOrEqual(t, strings.Count(comment, "- ConfigMap"), tc.findingsAtLeast)
			require.GreaterOrEqual(t, strings.Count(comment, "- 🔄 Deployment"), tc.entries)
			require.Less(t, strings.Index(comment, "### Validation"), strings.Index(comment, "### Rendered diff"))
			require.Less(t, strings.Index(comment, "### Rendered diff"), strings.Index(comment, "### Rollout impact"))
			require.Less(t, strings.Index(comment, "### Rollout impact"), strings.Index(comment, "### Live checks"))
			require.LessOrEqual(t, len(comment), tc.budget)
			require.Equal(t, 24, strings.Count(full, "- ConfigMap"))
			require.Equal(t, 60, strings.Count(full, "- 🔄 Deployment"))
		})
	}
}

func rolloutDiffOf(count int) string {
	return strings.TrimSpace(manyRollouts(count))
}
