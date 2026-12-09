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

func invalidConfigMapsWithLongNames(count, nameLen int) string {
	var build strings.Builder
	for i := range count {
		prefix := fmt.Sprintf("c%02d-", i)
		name := prefix + strings.Repeat("n", nameLen-len(prefix))
		fmt.Fprintf(&build, "---\n%s", strings.Replace(invalidConfigMap, "name: example", "name: "+name, 1))
	}
	return build.String()
}

func changedHADeployments(count int) string {
	rows := make([]string, 0, count)
	old, next := rolloutTemplates(`"replicas":3,`, `"replicas":3,"containers":[{"name":"api","image":"example:after"}]`)
	for i := range count {
		rows = append(rows, rolloutRow("Deployment", fmt.Sprintf("app-%d", i), "changed", old, next))
	}
	return rolloutDiff(strings.Join(rows, ","))
}

// Bosun's repro: 3 changed 3-replica Deployments without a PodDisruptionBudget
// and 24 invalid ConfigMaps with 240-character names, at a 6000-byte budget.
// The comment must stay within the budget and keep validation findings.
func TestBosunLongNameReproKeepsFindingsWithinTheBudget(t *testing.T) {
	repo := fixtureRepo(t)
	fake := fakeFlateWithResults(t, repo, flateResult{}, flateResult{stdout: changedHADeployments(3)}, flateResult{stdout: "[]"}, flateResult{stdout: "[]"},
		flateResult{stdout: invalidConfigMapsWithLongNames(24, 240)}, baseFlateResults{rollout: flateResult{stdout: "[]"}})
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := cli.Run([]string{"--path", repo, "--base", "main", "--flate", fake.path, "--output-dir", dir, "--schema-location", schemaMirror, "--max-comment-bytes", "6000"}, nil, &stdout, &stderr)
	require.Equal(t, 1, code, stderr.String())
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	require.LessOrEqual(t, len(comment), 6000)
	require.Contains(t, comment, "❌ 24 resources checked, 24 invalid")
	require.Positive(t, strings.Count(comment, "- ConfigMap `"))
}
