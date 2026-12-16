package cli_test

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/iuriaranda/fluxplan/internal/cli"
	"github.com/stretchr/testify/require"
)

// Bosun's repro, recorded from real flate 0.8.2: 3 changed 3-replica
// Deployments without a PodDisruptionBudget and 24 invalid ConfigMaps with
// long names, at a 6000-byte budget. The flate outputs and the
// ConfigMap schema are fixtures, so the test needs no network.
func TestBosunRecordedReproKeepsTheCommentWithinTheBudget(t *testing.T) {
	dir0 := "testdata/bosun-repro3"
	repo := fixtureRepo(t)
	fake := fakeFlateWithResults(t, repo, flateResult{}, flateResult{stdout: readFile(t, filepath.Join(dir0, "diff.json"))}, flateResult{stdout: "[]"}, flateResult{stdout: "[]"},
		flateResult{stdout: readFile(t, filepath.Join(dir0, "build.yaml"))}, baseFlateResults{rollout: flateResult{stdout: readFile(t, filepath.Join(dir0, "lookup.json"))}})
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := cli.Run([]string{"--path", repo, "--base", "main", "--flate", fake.path, "--output-dir", dir,
		"--schema-location", dir0 + "/schemas/{{.NormalizedKubernetesVersion}}-standalone/{{.ResourceKind}}{{.KindSuffix}}.json",
		"--max-comment-bytes", "6000"}, nil, &stdout, &stderr)
	require.Equal(t, 1, code, stderr.String())
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	require.Contains(t, comment, "❌ 27 resources checked, 24 invalid, 1 skipped (no schema)")
	require.LessOrEqual(t, len(comment), 6000)
	require.Positive(t, strings.Count(comment, "- ConfigMap `"))
}
